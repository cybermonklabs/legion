// Package gitblob reads blobs out of a git repository, any number of them in one
// git cat-file --batch.
package gitblob

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Read answers the content of each blob of ids, in the order of ids, read with one
// git cat-file --batch that run starts. run runs git with args and with stdin on its standard
// input, and answers its standard output: each caller decides where git stands. names[i] is what
// an error calls ids[i]. Read refuses, whole, an answer of git's that is not the blob asked for
// followed by the newline git writes after it.
func Read(run func(stdin io.Reader, args ...string) ([]byte, error), names, ids []string) ([][]byte, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := run(strings.NewReader(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	texts := make([][]byte, len(ids))
	for i, id := range ids {
		header, rest, _ := bytes.Cut(out, []byte("\n"))
		fields := strings.Fields(string(header))
		if len(fields) != 3 || fields[0] != id || fields[1] != "blob" {
			return nil, fmt.Errorf("%s: git cat-file --batch answered %q for the blob %s", names[i], header, id)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("%s: git cat-file --batch answered %q for the blob %s and %d bytes after it", names[i], header, id, len(rest))
		}
		texts[i], out = rest[:size:size], rest[size+1:]
	}
	if len(out) != 0 {
		last := len(ids) - 1
		return nil, fmt.Errorf("%s: git cat-file --batch answered %d bytes after the blob %s, the last asked for", names[last], len(out), ids[last])
	}
	return texts, nil
}
