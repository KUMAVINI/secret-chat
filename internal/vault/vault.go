// Package vault keeps the host's access token on this PC. Windows encrypts it
// for the signed-in Windows account, so a copy of the file is useless elsewhere.
package vault

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Vault struct {
	Dir string
}

// Default is the vault in the user's own application folder.
func Default() (Vault, error) {
	dir, err := os.UserConfigDir()
	return Vault{Dir: filepath.Join(dir, "SecretChat")}, err
}

func (v Vault) file() string { return filepath.Join(v.Dir, "token.bin") }

func (v Vault) Save(token string) error {
	sealed, err := crypt([]byte(token), true)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(v.Dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(v.file(), sealed, 0o600)
}

// Load returns the token, or "" if there is none.
func (v Vault) Load() (string, error) {
	sealed, err := os.ReadFile(v.file())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	plain, err := crypt(sealed, false)
	return string(plain), err
}

func (v Vault) Delete() error {
	err := os.Remove(v.file())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// crypt encrypts or decrypts with the key that Windows holds for this account.
func crypt(in []byte, encrypt bool) ([]byte, error) {
	if len(in) == 0 {
		return nil, errors.New("vault: nothing to work on")
	}
	src := windows.DataBlob{Size: uint32(len(in)), Data: &in[0]}
	var dst windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&src, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &dst)
	} else {
		err = windows.CryptUnprotectData(&src, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &dst)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(dst.Data)))
	return append([]byte(nil), unsafe.Slice(dst.Data, dst.Size)...), nil
}
