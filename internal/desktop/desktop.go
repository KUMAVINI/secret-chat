// Package desktop holds the few things the app needs from Windows itself.
package desktop

import (
	"errors"
	"os"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	openClipboard    = user32.NewProc("OpenClipboard")
	closeClipboard   = user32.NewProc("CloseClipboard")
	emptyClipboard   = user32.NewProc("EmptyClipboard")
	setClipboardData = user32.NewProc("SetClipboardData")
	registerFormat   = user32.NewProc("RegisterClipboardFormatW")
	flashWindowEx    = user32.NewProc("FlashWindowEx")

	globalAlloc  = kernel32.NewProc("GlobalAlloc")
	globalFree   = kernel32.NewProc("GlobalFree")
	globalLock   = kernel32.NewProc("GlobalLock")
	globalUnlock = kernel32.NewProc("GlobalUnlock")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// The presence of these formats, or a zero in them, asks Windows to keep the
// text out of the clipboard history (Win+V) and out of the cloud clipboard.
var privateFormats = []string{
	"ExcludeClipboardContentFromMonitorProcessing",
	"CanIncludeInClipboardHistory",
	"CanUploadToCloudClipboard",
}

// CopySecret puts text on the clipboard without leaving it in the history.
func CopySecret(text string) error {
	// The clipboard belongs to the thread that opened it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Another program may hold the clipboard for a moment.
	for try := 0; ; try++ {
		if r, _, err := openClipboard.Call(0); r != 0 {
			break
		} else if try == 20 {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
	defer closeClipboard.Call()
	if r, _, err := emptyClipboard.Call(); r == 0 {
		return err
	}

	// Mark it first, so that the text is never there without the marks.
	for _, name := range privateFormats {
		p, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return err
		}
		format, _, err := registerFormat.Call(uintptr(unsafe.Pointer(p)))
		if format == 0 {
			return err
		}
		if err := setClipboard(format, []uint16{0, 0}); err != nil {
			return err
		}
	}
	u, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	return setClipboard(cfUnicodeText, u)
}

func setClipboard(format uintptr, data []uint16) error {
	size := uintptr(len(data) * 2)
	mem, _, err := globalAlloc.Call(gmemMoveable, size)
	if mem == 0 {
		return err
	}
	ptr, _, err := globalLock.Call(mem)
	if ptr == 0 {
		globalFree.Call(mem)
		return err
	}
	windows.WriteProcessMemory(windows.CurrentProcess(), ptr, (*byte)(unsafe.Pointer(&data[0])), size, nil)
	globalUnlock.Call(mem)
	if r, _, err := setClipboardData.Call(format, mem); r == 0 {
		globalFree.Call(mem) // on success the memory belongs to Windows
		return err
	}
	return nil
}

type flashInfo struct {
	size    uint32
	hwnd    windows.HWND
	flags   uint32
	count   uint32
	timeout uint32
}

// Flash makes the taskbar button blink until the user looks at the window. It
// does nothing if the window is already in front.
func Flash() error {
	hwnd := ownWindow()
	if hwnd == 0 {
		return errors.New("no window")
	}
	if windows.GetForegroundWindow() == hwnd {
		return nil
	}
	const tray, untilForeground = 0x2, 0xC
	fi := flashInfo{hwnd: hwnd, flags: tray | untilForeground}
	fi.size = uint32(unsafe.Sizeof(fi))
	flashWindowEx.Call(uintptr(unsafe.Pointer(&fi)))
	return nil
}

var (
	foundWindow windows.HWND
	onWindow    = windows.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
		var pid uint32
		windows.GetWindowThreadProcessId(hwnd, &pid)
		if pid == uint32(os.Getpid()) && windows.IsWindowVisible(hwnd) {
			foundWindow = hwnd
			return 0
		}
		return 1
	})
	findLock = make(chan struct{}, 1)
)

// ownWindow finds the visible top-level window of this process.
func ownWindow() windows.HWND {
	findLock <- struct{}{}
	defer func() { <-findLock }()
	foundWindow = 0
	windows.EnumWindows(onWindow, nil)
	return foundWindow
}
