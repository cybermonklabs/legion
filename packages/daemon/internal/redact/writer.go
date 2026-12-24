package redact

import (
	"bytes"
	"io"
)

var separator = []byte("://")

func Writer(w io.Writer) io.Writer {
	switch w := w.(type) {
	case nil:
		return nil
	case urlWriter:
		return w
	}
	return urlWriter{out: w}
}

type urlWriter struct{ out io.Writer }

func (w urlWriter) Write(p []byte) (int, error) {
	if !bytes.Contains(p, separator) {
		return w.out.Write(p)
	}
	text := URLCredentials(string(p))
	if text == string(p) {
		return w.out.Write(p)
	}
	if _, err := io.WriteString(w.out, text); err != nil {
		return 0, err
	}
	return len(p), nil
}
