// Copyright 2010 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in artifact_upload_multipart_LICENSE.

package documents

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/textproto"
	"path/filepath"
	"strings"
)

type artifactMultipartReader struct {
	bufReader        *bufio.Reader
	currentPart      *artifactMultipartPart
	partsRead        int
	nl               []byte
	nlDashBoundary   []byte
	dashBoundaryDash []byte
	dashBoundary     []byte
}

type artifactMultipartPart struct {
	header            textproto.MIMEHeader
	headerSize        int64
	reader            *artifactMultipartReader
	disposition       string
	dispositionParams map[string]string
	content           io.Reader
	n                 int
	total             int64
	err               error
	readErr           error
}

func newArtifactMultipartReader(r io.Reader, boundary string) *artifactMultipartReader {
	b := []byte("\r\n--" + boundary + "--")
	return &artifactMultipartReader{
		bufReader:        bufio.NewReaderSize(&artifactMultipartStickyReader{reader: r}, 4096),
		nl:               b[:2],
		nlDashBoundary:   b[:len(b)-2],
		dashBoundaryDash: b[2:],
		dashBoundary:     b[2 : len(b)-2],
	}
}

type artifactMultipartStickyReader struct {
	reader io.Reader
	err    error
}

func (r *artifactMultipartStickyReader) Read(p []byte) (n int, err error) {
	if r.err != nil {
		return 0, r.err
	}
	n, r.err = r.reader.Read(p)
	if n > 0 && r.err == io.EOF {
		return n, nil
	}
	return n, r.err
}

func (r *artifactMultipartReader) nextPart(memory int64, counts *artifactMultipartCount) (*artifactMultipartPart, error) {
	if r.currentPart != nil {
		_, _ = io.Copy(io.Discard, r.currentPart)
		r.currentPart.header = nil
		r.currentPart.dispositionParams = nil
		r.currentPart = nil
	}
	if string(r.dashBoundary) == "--" {
		return nil, fmt.Errorf("multipart: boundary is empty")
	}
	expectNewPart := false
	for {
		line, err := r.bufReader.ReadSlice('\n')
		if err == io.EOF && r.isFinalBoundary(line) {
			if err := counts.finish(); err != nil {
				return nil, err
			}
			return nil, io.EOF
		}
		if err != nil {
			return nil, fmt.Errorf("multipart: NextPart: %w", err)
		}
		if r.isBoundaryDelimiterLine(line) {
			r.partsRead++
			if err := counts.beginPart(); err != nil {
				return nil, err
			}
			header, size, err := readArtifactMultipartHeader(r.bufReader, memory, counts)
			if err != nil {
				return nil, err
			}
			part := &artifactMultipartPart{header: header, headerSize: size, reader: r}
			part.content = artifactMultipartPartReader{part}
			if strings.EqualFold(header.Get("Content-Transfer-Encoding"), "quoted-printable") {
				header.Del("Content-Transfer-Encoding")
				part.content = quotedprintable.NewReader(part.content)
			}
			r.currentPart = part
			return part, nil
		}
		if r.isFinalBoundary(line) {
			if err := counts.finish(); err != nil {
				return nil, err
			}
			return nil, io.EOF
		}
		if expectNewPart {
			return nil, fmt.Errorf("multipart: expecting a new Part; got line %q", string(line))
		}
		if r.partsRead == 0 {
			continue
		}
		if bytes.Equal(line, r.nl) {
			expectNewPart = true
			continue
		}
		return nil, fmt.Errorf("multipart: unexpected line in Next(): %q", line)
	}
}

func (p *artifactMultipartPart) formName() string {
	if p.dispositionParams == nil {
		p.parseContentDisposition()
	}
	if p.disposition != "form-data" {
		return ""
	}
	return p.dispositionParams["name"]
}

func (p *artifactMultipartPart) fileName() string {
	if p.dispositionParams == nil {
		p.parseContentDisposition()
	}
	filename := p.dispositionParams["filename"]
	if filename == "" {
		return ""
	}
	return filepath.Base(filename)
}

func (p *artifactMultipartPart) parseContentDisposition() {
	var err error
	p.disposition, p.dispositionParams, err = mime.ParseMediaType(p.header.Get("Content-Disposition"))
	if err != nil {
		p.dispositionParams = map[string]string{}
	}
}

func (p *artifactMultipartPart) Read(d []byte) (int, error) {
	return p.content.Read(d)
}

type artifactMultipartPartReader struct{ part *artifactMultipartPart }

func (pr artifactMultipartPartReader) Read(d []byte) (int, error) {
	p := pr.part
	br := p.reader.bufReader
	for p.n == 0 && p.err == nil {
		peek, _ := br.Peek(br.Buffered())
		p.n, p.err = scanArtifactMultipartBoundary(peek, p.reader.dashBoundary, p.reader.nlDashBoundary, p.total, p.readErr)
		if p.n == 0 && p.err == nil {
			_, p.readErr = br.Peek(len(peek) + 1)
			if p.readErr == io.EOF {
				p.readErr = io.ErrUnexpectedEOF
			}
		}
	}
	if p.n == 0 {
		return 0, p.err
	}
	n := len(d)
	if n > p.n {
		n = p.n
	}
	n, _ = br.Read(d[:n])
	p.total += int64(n)
	p.n -= n
	if p.n == 0 {
		return n, p.err
	}
	return n, nil
}

func scanArtifactMultipartBoundary(buf, dashBoundary, nlDashBoundary []byte, total int64, readErr error) (int, error) {
	if total == 0 {
		if bytes.HasPrefix(buf, dashBoundary) {
			switch matchArtifactMultipartBoundary(buf, dashBoundary, readErr) {
			case -1:
				return len(dashBoundary), nil
			case 0:
				return 0, nil
			case 1:
				return 0, io.EOF
			}
		}
		if bytes.HasPrefix(dashBoundary, buf) {
			return 0, readErr
		}
	}
	if i := bytes.Index(buf, nlDashBoundary); i >= 0 {
		switch matchArtifactMultipartBoundary(buf[i:], nlDashBoundary, readErr) {
		case -1:
			return i + len(nlDashBoundary), nil
		case 0:
			return i, nil
		case 1:
			return i, io.EOF
		}
	}
	if bytes.HasPrefix(nlDashBoundary, buf) {
		return 0, readErr
	}
	i := bytes.LastIndexByte(buf, nlDashBoundary[0])
	if i >= 0 && bytes.HasPrefix(nlDashBoundary, buf[i:]) {
		return i, nil
	}
	return len(buf), readErr
}

func matchArtifactMultipartBoundary(buf, prefix []byte, readErr error) int {
	if len(buf) == len(prefix) {
		if readErr != nil {
			return 1
		}
		return 0
	}
	c := buf[len(prefix)]
	if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
		return 1
	}
	if c == '-' {
		if len(buf) == len(prefix)+1 {
			if readErr != nil {
				return -1
			}
			return 0
		}
		if buf[len(prefix)+1] == '-' {
			return 1
		}
	}
	return -1
}

func (r *artifactMultipartReader) isFinalBoundary(line []byte) bool {
	if !bytes.HasPrefix(line, r.dashBoundaryDash) {
		return false
	}
	rest := bytes.TrimLeft(line[len(r.dashBoundaryDash):], " \t")
	return len(rest) == 0 || bytes.Equal(rest, r.nl)
}

func (r *artifactMultipartReader) isBoundaryDelimiterLine(line []byte) bool {
	if !bytes.HasPrefix(line, r.dashBoundary) {
		return false
	}
	rest := bytes.TrimLeft(line[len(r.dashBoundary):], " \t")
	if r.partsRead == 0 && len(rest) == 1 && rest[0] == '\n' {
		r.nl = r.nl[1:]
		r.nlDashBoundary = r.nlDashBoundary[1:]
	}
	return bytes.Equal(rest, r.nl)
}
