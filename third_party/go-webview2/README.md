# go-webview2, changed for Secret Chat

The parts of [github.com/wailsapp/go-webview2](https://github.com/wailsapp/go-webview2)
v1.0.22 that Wails uses, MIT licensed (see `LICENSE`; `webviewloader` has its own).
Tests, the native loader and its DLLs are left out.

Changes, all marked with `Secret Chat` in the source:

- `pkg/edge/private.go` is new. The browser behind the window runs in InPrivate
  mode and finds no server on the internet.
- `pkg/edge/chromium.go` uses it and turns off autofill, which would write what
  is typed to the disk.
