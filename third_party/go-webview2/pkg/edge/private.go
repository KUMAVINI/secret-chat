//go:build windows

package edge

// Secret Chat: this file is not part of the original library.

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// MinVersion is the oldest WebView2 that has InPrivate mode.
const MinVersion = "101.0.1210.39"

// Args are given to the browser in addition to those that Wails sets.
var Args = []string{
	// Left alone, the browser reports to Microsoft at every start. The window
	// shows only what comes with the program and needs no server at all, so the
	// browser gets told that there are none.
	`--host-resolver-rules="MAP * ~NOTFOUND"`,
	"--no-proxy-server",
}

// Places of the methods in Microsoft's interfaces, as listed in WebView2.h.
const (
	queryInterface = 0
	release        = 2

	putIsInPrivateModeEnabled = 6 // ICoreWebView2ControllerOptions

	createControllerOptions     = 20 // ICoreWebView2Environment10
	createControllerWithOptions = 21
)

type comObject struct {
	vtbl *[createControllerWithOptions + 1]uintptr
}

//go:uintptrescapes
func (o *comObject) call(method int, args ...uintptr) error {
	hr, _, _ := syscall.SyscallN(o.vtbl[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	if int32(hr) < 0 {
		return syscall.Errno(hr)
	}
	return nil
}

// createPrivateController does what CreateCoreWebView2Controller does, but in
// InPrivate mode: the browser keeps what it remembers in memory only.
func (e *ICoreWebView2Environment) createPrivateController(parent uintptr, handler *iCoreWebView2CreateCoreWebView2ControllerCompletedHandler) error {
	iid := windows.GUID{Data1: 0xee0eb9df, Data2: 0x6f12, Data3: 0x46ce, Data4: [8]byte{0xb5, 0x3f, 0x3f, 0x47, 0xb9, 0xc9, 0x28, 0xe0}}
	var env10, options *comObject
	err := (*comObject)(unsafe.Pointer(e)).call(queryInterface, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&env10)))
	if err != nil {
		return fmt.Errorf("WebView2 has no InPrivate mode: %w", err)
	}
	defer env10.call(release)
	if err := env10.call(createControllerOptions, uintptr(unsafe.Pointer(&options))); err != nil {
		return fmt.Errorf("could not prepare InPrivate mode: %w", err)
	}
	defer options.call(release)
	if err := options.call(putIsInPrivateModeEnabled, 1); err != nil {
		return fmt.Errorf("could not turn on InPrivate mode: %w", err)
	}
	return env10.call(createControllerWithOptions, parent, uintptr(unsafe.Pointer(options)), uintptr(unsafe.Pointer(handler)))
}
