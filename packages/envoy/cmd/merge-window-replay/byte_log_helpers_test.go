package main

import "github.com/cybermonklabs/legion/internal/testkit/logtest"

type byteLog struct {
	logtest.Buffer
}

func (l *byteLog) Bytes() []byte { return []byte(l.String()) }
