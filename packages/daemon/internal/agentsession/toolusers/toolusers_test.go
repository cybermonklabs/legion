package toolusers

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestToolUsersRefuseInvalidEntries(t *testing.T) {
	t.Parallel()
	const uid = 65534
	accounts := map[string]User{
		"nobody": {Name: "nobody", UID: uid, GID: uid, Groups: []uint32{uid}},
		"root":   {Name: "root", Groups: []uint32{0}},
	}
	lookup := func(_ context.Context, name string) (User, bool, error) {
		u, ok := accounts[name]
		return u, ok, nil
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
		{"executor", "users: [nobody]\n", uid, false},
		{"missing", "users: [legion_n5e_no_such_user_907826]\n", executorUID, false},
		{"unknown key", "users: [nobody]\nother: true\n", executorUID, false},
		{"second document", "users: [nobody]\n---\nusers: [root]\n", executorUID, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parse(context.Background(), []byte(tc.yaml), tc.executor, lookup)
			if (err == nil) != tc.ok {
				t.Fatalf("parse users: %v, want success=%v", err, tc.ok)
			}
			if tc.ok {
				if len(got) != 1 || got["nobody"].Name != "nobody" || got["nobody"].UID != uid || len(got["nobody"].Groups) == 0 {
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
	if _, err := Load(context.Background(), path, 0xfffffffe); err == nil {
		t.Fatal("accepted a group-writable users file")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), link, 0xfffffffe); err == nil {
		t.Fatal("accepted a symlinked users file")
	}
}
