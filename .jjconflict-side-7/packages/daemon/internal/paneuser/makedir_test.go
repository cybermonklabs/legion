package paneuser

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestEachMakerDoesWhatItsNameSaysToADirectoryThatStands(t *testing.T) {
	t.Parallel()
	paneUser := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
	var none Modes
	for _, tc := range []struct {
		name        string
		make        func(path string) error
		stood, want fs.FileMode
	}{
		{
			name:  "MakeDirIfMissing under a pane user leaves a directory the pane user made",
			make:  func(path string) error { return paneUser.MakeDirIfMissing(path, paneUser.SharedDir()) },
			stood: 0o700, want: 0o700,
		},
		{
			name: "MakeDirIfMissing under a pane user gives what it made the pane user's mode",
			make: func(path string) error { return paneUser.MakeDirIfMissing(path, paneUser.SharedDir()) },
			want: fs.ModeSetgid | 0o770,
		},
		{
			name:  "MakeDir under a pane user gives one an earlier run left the pane user's mode",
			make:  func(path string) error { return paneUser.MakeDir(path, paneUser.SharedDir()) },
			stood: 0o700, want: fs.ModeSetgid | 0o770,
		},
		{
			name:  "MakeDirForPaneUser under a pane user gives one an earlier run left the pane user's mode",
			make:  func(path string) error { return paneUser.MakeDirForPaneUser(path, paneUser.SharedDir()) },
			stood: 0o700, want: fs.ModeSetgid | 0o770,
		},
		{
			name:  "MakeDirIfMissing with no pane user leaves one an operator widened",
			make:  func(path string) error { return none.MakeDirIfMissing(path, none.SharedDir()) },
			stood: 0o755, want: 0o755,
		},
		{
			name:  "MakeDir with no pane user brings one an operator widened back to 0700",
			make:  func(path string) error { return none.MakeDir(path, none.Dir()) },
			stood: 0o755, want: 0o700,
		},
		{
			name:  "MakeDirForPaneUser with no pane user leaves one an operator widened",
			make:  func(path string) error { return none.MakeDirForPaneUser(path, none.SharedDir()) },
			stood: 0o755, want: 0o755,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "made")
			if tc.stood != 0 {
				if err := os.Mkdir(path, tc.stood); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, tc.stood); err != nil {
					t.Fatal(err)
				}
			}

			if err := tc.make(path); err != nil {
				t.Fatalf("make %s: %v", path, err)
			}

			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm() | info.Mode()&fs.ModeSetgid; got != tc.want {
				t.Errorf("%s is %v after the maker ran, want %v", path, got, tc.want)
			}
		})
	}
}
