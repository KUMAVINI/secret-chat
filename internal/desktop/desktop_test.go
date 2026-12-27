package desktop

import (
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// privateClipboard gives this process a window station of its own, and with it
// a clipboard of its own, so that the test leaves the user's clipboard alone.
func privateClipboard(t *testing.T) {
	t.Helper()
	create := user32.NewProc("CreateWindowStationW")
	setStation := user32.NewProc("SetProcessWindowStation")
	createDesktop := user32.NewProc("CreateDesktopW")
	setDesktop := user32.NewProc("SetThreadDesktop")

	station, _, err := create.Call(0, 0, 0x37F, 0)
	if station == 0 {
		t.Skipf("cannot create a window station: %v", err)
	}
	if r, _, err := setStation.Call(station); r == 0 {
		t.Skipf("cannot switch the window station: %v", err)
	}
	name, _ := windows.UTF16PtrFromString("test")
	desk, _, err := createDesktop.Call(uintptr(unsafe.Pointer(name)), 0, 0, 0, 0x1FF, 0)
	if desk == 0 {
		t.Skipf("cannot create a desktop: %v", err)
	}
	if r, _, err := setDesktop.Call(desk); r == 0 {
		t.Skipf("cannot switch the desktop: %v", err)
	}
}

func readClipboard(t *testing.T, format uintptr, units int) []uint16 {
	t.Helper()
	get := user32.NewProc("GetClipboardData")
	mem, _, err := get.Call(format)
	if mem == 0 {
		t.Fatalf("format %d is not on the clipboard: %v", format, err)
	}
	ptr, _, _ := globalLock.Call(mem)
	defer globalUnlock.Call(mem)
	out := make([]uint16, units)
	windows.ReadProcessMemory(windows.CurrentProcess(), ptr, (*byte)(unsafe.Pointer(&out[0])), uintptr(units*2), nil)
	return out
}

func TestCopySecret(t *testing.T) {
	runtime.LockOSThread() // the desktop is set for this thread
	privateClipboard(t)
	const text = "초대 코드 AbC-123_"
	if err := CopySecret(text); err != nil {
		t.Fatal(err)
	}
	if r, _, err := openClipboard.Call(0); r == 0 {
		t.Fatal(err)
	}
	defer closeClipboard.Call()
	want, _ := windows.UTF16FromString(text)
	if got := windows.UTF16ToString(readClipboard(t, cfUnicodeText, len(want))); got != text {
		t.Fatalf("got %q", got)
	}
	for _, name := range privateFormats {
		p, _ := windows.UTF16PtrFromString(name)
		format, _, _ := registerFormat.Call(uintptr(unsafe.Pointer(p)))
		if got := readClipboard(t, format, 2); got[0] != 0 || got[1] != 0 {
			t.Errorf("%s is %v, want zero", name, got)
		}
	}
}
