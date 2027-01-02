package clitest

import "testing"

func TestTraceParse(t *testing.T) {
	rb := &readBoundary{binaries: map[string]bool{"/bin/prog": true}}
	trace := `100   execve("/bin/prog", ["prog"], 0x7ffc0 /* 3 vars */) = 0
101   openat(AT_FDCWD, "/sys/devices/system/cpu/online", O_RDONLY|O_CLOEXEC <unfinished ...>
100   openat(-1, "serverentry-parsing-ended", O_RDONLY|O_CLOEXEC) = -1 EBADF (Bad file descriptor)
101   <... openat resumed>) = 3
100   newfstatat(AT_FDCWD, "/home/settings.json", {st_mode=S_IFREG|0600, st_size=3, ...}, 0) = 0
100   openat(AT_FDCWD, "/home/settings.json", O_RDONLY|O_CLOEXEC) = -1 ENOENT (No such file or directory)
100   openat(AT_FDCWD, "/home/settings.json", O_RDONLY|O_CLOEXEC) = 7
100   openat(AT_FDCWD, "/home/settings.json", O_RDONLY|O_PATH|O_CLOEXEC) = 8
100   openat(AT_FDCWD, "/home/settings.json", O_WRONLY|O_CREAT|O_CLOEXEC, 0600) = 9
102   openat(AT_FDCWD, "/home/settings.json", O_RDWR|O_CLOEXEC <unfinished ...>
100   connect(10, {sa_family=AF_INET, sin_port=htons(9), sin_addr=inet_addr("127.0.0.1")}, 16) = -1 ECONNREFUSED (Connection refused)
102   <... openat resumed>) = 11
`
	records, execs, mainPid := rb.parse(trace, "/bin/prog")
	if execs != 1 || mainPid != "100" {
		t.Fatalf("parse found %d execve of the program by thread %q, want 1 by thread 100", execs, mainPid)
	}
	type want struct {
		text       string
		pid        string
		marker     bool
		readOnly   bool
		readOpened bool
	}
	wants := []want{
		{text: "execve <executable>", pid: "100"},
		{text: "openat /sys/devices/system/cpu/online", pid: "101", readOnly: true, readOpened: true},
		{text: "openat serverentry-parsing-ended", pid: "100", marker: true, readOnly: true},
		{text: "newfstatat /home/settings.json", pid: "100"},
		{text: "openat /home/settings.json", pid: "100", readOnly: true},
		{text: "openat /home/settings.json", pid: "100", readOnly: true, readOpened: true},
		{text: "openat /home/settings.json", pid: "100"},
		{text: "openat /home/settings.json", pid: "100"},
		{text: "openat /home/settings.json", pid: "102", readOpened: true},
		{text: "connect 127.0.0.1:9", pid: "100"},
	}
	if len(records) != len(wants) {
		t.Fatalf("parse gave %d records, want %d: %v", len(records), len(wants), records)
	}
	for i, w := range wants {
		r := records[i]
		got := want{text: r.String(), pid: r.pid, marker: r.marker, readOnly: r.readOnly(), readOpened: r.readOpened()}
		if got != w {
			t.Errorf("record %d: %+v, want %+v", i, got, w)
		}
	}
}

func TestPostParseFileInCallDir(t *testing.T) {
	for file, want := range map[string]bool{
		"$XDG_CONFIG_HOME/fixture/settings.json": true,
		"$TMPDIR/state":                          true,
		"settings.json":                          true,
		"$PWD/sub/settings.json":                 true,
		"$HOME":                                  false,
		"/etc/fixture.conf":                      false,
		"$HOME/../../etc/fixture.conf":           false,
		"../settings.json":                       false,
		"$SHELL/settings.json":                   false,
		"/x$HOME/settings.json":                  false,
	} {
		if got := inCallDir(file); got != want {
			t.Errorf("inCallDir(%q) = %t, want %t", file, got, want)
		}
	}
}
