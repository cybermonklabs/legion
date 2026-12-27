package toolwrap

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"testing"
)

func TestToolUsersRefuseInvalidEntries(t *testing.T) {
	t.Parallel()
	u, err := user.Lookup("nobody")
	if err != nil {
		t.Skipf("the fixture needs a non-root nobody account: %v", err)
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil || uid == 0 {
		t.Fatalf("nobody's uid %q: %v", u.Uid, err)
	}
	if _, err := user.Lookup("legion_n5e_no_such_user_907826"); err == nil {
		t.Fatal("the missing-user control account exists")
	}
	const executorUID = uint32(0xfffffffe)
	cases := []struct {
		name, yaml string
		executor   uint32
		ok         bool
	}{
		{"allowed", "users: [nobody]\n", executorUID, true},
		{"duplicate", "users: [nobody, nobody]\n", executorUID, false},
		{"empty", "users: ['']\n", executorUID, false},
		{"root", "users: [root]\n", executorUID, false},
		{"executor", "users: [nobody]\n", uint32(uid), false},
		{"missing", "users: [legion_n5e_no_such_user_907826]\n", executorUID, false},
		{"unknown key", "users: [nobody]\nother: true\n", executorUID, false},
		{"second document", "users: [nobody]\n---\nusers: [root]\n", executorUID, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseToolUsers(context.Background(), []byte(tc.yaml), tc.executor)
			if (err == nil) != tc.ok {
				t.Fatalf("parse users: %v, want success=%v", err, tc.ok)
			}
			if tc.ok {
				if len(got) != 1 || got["nobody"].Name != "nobody" || got["nobody"].UID != uint32(uid) || len(got["nobody"].Groups) == 0 {
					t.Fatalf("allowed users = %+v, want nobody uid %d", got, uid)
				}
			}
		})
	}
}

func TestToolUsersRefuseUntrustedConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "tool-users.yaml")
	if err := os.WriteFile(path, []byte("users: [nobody]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := loadToolUsers(context.Background(), path, 0xfffffffe); err == nil {
		t.Fatal("accepted a group-writable users file")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := loadToolUsers(context.Background(), link, 0xfffffffe); err == nil {
		t.Fatal("accepted a symlinked users file")
	}
}
