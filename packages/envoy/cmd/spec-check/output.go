package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

type output struct {
	w   io.Writer
	err error
}

func (o *output) Write(p []byte) (int, error) {
	if o.err != nil {
		return 0, o.err
	}
	n, err := o.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	o.err = err
	return n, err
}

func printJSON(stdout, stderr io.Writer, dir string, value any) int {
	line, err := json.Marshal(value)
	if err != nil {
		say(stderr, "%s: %s", dir, err)
		return 2
	}
	fmt.Fprintln(stdout, strings.ReplaceAll(string(line), "##[", `##\u005b`))
	return 0
}
