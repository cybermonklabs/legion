package documents

import (
	"bytes"
	"io"
	"iter"
	"math"
	"mime/multipart"
)

const artifactMultipartCountBoundary = "artifact-upload-count"

type artifactMultipartCount struct {
	source        artifactMultipartMetadata
	resume        func() (struct{}, bool)
	stop          func()
	err           error
	started       bool
	headerStarted bool
}

type artifactMultipartMetadata struct {
	head       string
	line       []byte
	folds      int
	foldOffset int
	end        [3]byte
	endOffset  int
	endSize    int
	eof        bool
	yield      func(struct{}) bool
}

func newArtifactMultipartCount() *artifactMultipartCount {
	counts := &artifactMultipartCount{}
	counts.resume, counts.stop = iter.Pull(func(yield func(struct{}) bool) {
		counts.source.yield = yield
		_, counts.err = multipart.NewReader(&counts.source, artifactMultipartCountBoundary).ReadForm(math.MaxInt64)
	})
	_, _ = counts.resume()
	return counts
}

func (c *artifactMultipartCount) close() {
	if c.stop != nil {
		c.stop()
		c.resume = nil
		c.stop = nil
		c.source = artifactMultipartMetadata{}
	}
}

func (c *artifactMultipartCount) advance() error {
	_, _ = c.resume()
	return c.err
}

func (c *artifactMultipartCount) beginPart() error {
	c.source.head = "--" + artifactMultipartCountBoundary + "\r\n"
	if c.started {
		c.source.head = "\r\n--" + artifactMultipartCountBoundary + "\r\n"
	}
	c.started = true
	c.headerStarted = false
	return c.advance()
}

func (c *artifactMultipartCount) header(line []byte, next byte) error {
	if c.headerStarted {
		line = line[1:]
	}
	c.source.line = bytes.TrimRight(line, " ")
	c.source.folds = len(line) - len(c.source.line)
	c.source.end = [3]byte{'\r', '\n', next}
	c.source.endOffset = 0
	c.source.endSize = 3
	c.headerStarted = true
	return c.advance()
}

func (c *artifactMultipartCount) endHeaders() error {
	c.source.head = "\r\n"
	if c.headerStarted {
		c.source.head = "\n"
	}
	return c.advance()
}

func (c *artifactMultipartCount) finish() error {
	c.source.head = "--" + artifactMultipartCountBoundary + "--\r\n"
	if c.started {
		c.source.head = "\r\n--" + artifactMultipartCountBoundary + "--\r\n"
	}
	c.source.eof = true
	return c.advance()
}

func (r *artifactMultipartMetadata) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if len(r.head) > 0 {
			n := copy(p, r.head)
			r.head = r.head[n:]
			return n, nil
		}
		if len(r.line) > 0 {
			n := copy(p, r.line)
			r.line = r.line[n:]
			if len(r.line) == 0 {
				r.line = nil
			}
			return n, nil
		}
		if r.folds > 0 {
			n := copy(p, "\r\n "[r.foldOffset:])
			r.foldOffset += n
			if r.foldOffset == 3 {
				r.folds--
				r.foldOffset = 0
			}
			return n, nil
		}
		if r.endOffset < r.endSize {
			n := copy(p, r.end[r.endOffset:r.endSize])
			r.endOffset += n
			return n, nil
		}
		if r.eof || !r.yield(struct{}{}) {
			return 0, io.EOF
		}
	}
}
