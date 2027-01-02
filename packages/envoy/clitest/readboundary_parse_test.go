package clitest

import "testing"

func TestTraceParse(t *testing.T) {
	rb := &readBoundary{binaries: map[string]bool{"/bin/prog": true}}
	trace := `100   execve("/bin/prog", ["prog"], 0x7ffc0 /* 3 vars */) = 0
101   openat(AT_FDCWD, "/sys/devices/system/cpu/online", O_RDONLY|O_CLOEXEC <unfinished ...>
100   openat(-1, "serverentry-parsing-ended", O_RDONLY|O_CLOEXEC) = -1 EBADF (Bad file descriptor)
101   <... openat resumed>) = 3
100   newfstatat(AT_FDCWD, "/home/settings.json", {st_mode=S_IFREG|0600, st_size=9, ...}, 0) = 0
100   openat(AT_FDCWD, "/home/settings.json", O_RDONLY|O_CLOEXEC) = -1 ENOENT (No such file or directory)
100   openat(AT_FDCWD, "/home/settings.json", O_RDONLY|O_CLOEXEC) = 7
101   read(7,  <unfinished ...>
100   openat(AT_FDCWD, "/home/settings.json", O_RDONLY|O_PATH|O_CLOEXEC) = 8
101   <... read resumed>"{\"a\": 1}\n", 512) = 9
100   close(7)                          = 0
100   openat(AT_FDCWD, "/home/settings.json", O_WRONLY|O_CREAT|O_CLOEXEC, 0600) = 9
102   openat(AT_FDCWD, "/home/settings.json", O_RDWR|O_CLOEXEC <unfinished ...>
100   connect(10, {sa_family=AF_INET, sin_port=htons(9), sin_addr=inet_addr("127.0.0.1")}, 16) = -1 ECONNREFUSED (Connection refused)
102   <... openat resumed>) = 11
102   pread64(11, "0123456789012345678901234567890"..., 64, 4) = 40
`
	records, execs := rb.parse(trace, "/bin/prog")
	if execs != 1 {
		t.Fatalf("parse found %d execve of the program, want 1", execs)
	}
	type want struct {
		text       string
		pid        string
		marker     bool
		readOpened bool
		fd, result int
		data       string
	}
	wants := []want{
		{text: "execve <executable>", pid: "100", fd: -1},
		{text: "openat /sys/devices/system/cpu/online", pid: "101", readOpened: true, fd: -1, result: 3},
		{text: "openat serverentry-parsing-ended", pid: "100", marker: true, fd: -1, result: -1},
		{text: "newfstatat /home/settings.json", pid: "100", fd: -1},
		{text: "openat /home/settings.json", pid: "100", fd: -1, result: -1},
		{text: "openat /home/settings.json", pid: "100", readOpened: true, fd: -1, result: 7},
		{text: "read 7", pid: "101", fd: 7, result: 9, data: "{\"a\": 1}\n"},
		{text: "openat /home/settings.json", pid: "100", fd: -1, result: 8},
		{text: "close 7", pid: "100", fd: 7},
		{text: "openat /home/settings.json", pid: "100", fd: -1, result: 9},
		{text: "openat /home/settings.json", pid: "102", readOpened: true, fd: -1, result: 11},
		{text: "connect 127.0.0.1:9", pid: "100", fd: -1, result: -1},
		{text: "pread64 11", pid: "102", fd: 11, result: 40, data: "0123456789012345678901234567890"},
	}
	if len(records) != len(wants) {
		t.Fatalf("parse gave %d records, want %d: %v", len(records), len(wants), records)
	}
	for i, w := range wants {
		r := records[i]
		got := want{text: r.String(), pid: r.pid, marker: r.marker, readOpened: r.readOpened(), fd: r.fd, result: r.result}
		if r.reads() {
			got.data = r.readData()
		}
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
		"/clitest-call/HOME/settings.json":       false,
		"\x00call/HOME/settings.json":            false,
	} {
		if got := inCallDir(file); got != want {
			t.Errorf("inCallDir(%q) = %t, want %t", file, got, want)
		}
	}
}

func TestTraceableContent(t *testing.T) {
	for content, want := range map[string]bool{
		"{}\n":          true,
		"a\tb":          true,
		"":              false,
		"caf\u00e9":     false,
		"bell\a":        false,
		"nul\x00inside": false,
	} {
		if got := traceable(content); got != want {
			t.Errorf("traceable(%q) = %t, want %t", content, got, want)
		}
	}
}
