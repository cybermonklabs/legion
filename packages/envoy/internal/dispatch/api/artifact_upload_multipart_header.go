// Copyright 2010 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in artifact_upload_multipart_LICENSE.

package api

import (
	"bufio"
	"bytes"
	"fmt"
	"mime/multipart"
	"net/textproto"
	"strings"
)

type artifactMultipartHeaderReader struct {
	reader *bufio.Reader
	buf    []byte
}

func readArtifactMultipartHeader(reader *bufio.Reader, memory int64) (textproto.MIMEHeader, error) {
	r := artifactMultipartHeaderReader{reader: reader}
	var values []string
	hint := r.upcomingHeaderKeys()
	if hint > 0 {
		values = make([]string, hint)
	}
	header := make(textproto.MIMEHeader, hint)
	if peek, err := reader.Peek(1); err == nil && (peek[0] == ' ' || peek[0] == '\t') {
		line, err := r.readLine(80)
		if err != nil {
			return header, err
		}
		return header, textproto.ProtocolError(fmt.Sprintf("malformed MIME header initial line: %q", line))
	}
	for {
		line, err := r.readContinuedLine(memory)
		if len(line) == 0 {
			return header, err
		}
		name, value, found := bytes.Cut(line, []byte{':'})
		if !found {
			return header, textproto.ProtocolError(fmt.Sprintf("malformed MIME header line: %q", line))
		}
		key, ok := artifactMultipartHeaderKey(name)
		if !ok {
			return header, textproto.ProtocolError(fmt.Sprintf("malformed MIME header line: %q", line))
		}
		for _, c := range value {
			if c != '\t' && (c < ' ' || c == 0x7f) {
				return header, textproto.ProtocolError(fmt.Sprintf("malformed MIME header line: %q", line))
			}
		}
		text := string(bytes.TrimLeft(value, " \t"))
		previous := header[key]
		if previous == nil {
			memory -= int64(len(key)) + 200
		}
		memory -= int64(len(text))
		if memory < 0 {
			return header, multipart.ErrMessageTooLarge
		}
		if previous == nil && len(values) > 0 {
			previous, values = values[:1:1], values[1:]
			previous[0] = text
			header[key] = previous
		} else {
			header[key] = append(previous, text)
		}
		if err != nil {
			return header, err
		}
	}
}

func (r *artifactMultipartHeaderReader) readLine(limit int64) ([]byte, error) {
	var line []byte
	for {
		fragment, more, err := r.reader.ReadLine()
		if err != nil {
			return nil, err
		}
		if int64(len(line))+int64(len(fragment)) > limit {
			return nil, multipart.ErrMessageTooLarge
		}
		if line == nil && !more {
			return fragment, nil
		}
		line = append(line, fragment...)
		if !more {
			return line, nil
		}
	}
}

func (r *artifactMultipartHeaderReader) readContinuedLine(limit int64) ([]byte, error) {
	line, err := r.readLine(limit)
	if err != nil {
		return nil, err
	}
	if len(line) == 0 {
		return line, nil
	}
	if bytes.IndexByte(line, ':') < 0 {
		return nil, textproto.ProtocolError(fmt.Sprintf("malformed MIME header: missing colon: %q", line))
	}
	if r.reader.Buffered() > 1 {
		peek, _ := r.reader.Peek(2)
		if len(peek) > 0 && (peek[0] >= 'a' && peek[0] <= 'z' || peek[0] >= 'A' && peek[0] <= 'Z' || peek[0] == '\n') ||
			len(peek) == 2 && peek[0] == '\r' && peek[1] == '\n' {
			return bytes.Trim(line, " \t"), nil
		}
	}
	r.buf = append(r.buf[:0], bytes.Trim(line, " \t")...)
	limit -= int64(len(r.buf))
	for r.skipSpace() > 0 {
		r.buf = append(r.buf, ' ')
		if int64(len(r.buf)) >= limit {
			return nil, multipart.ErrMessageTooLarge
		}
		line, err := r.readLine(limit - int64(len(r.buf)))
		if err != nil {
			return nil, err
		}
		r.buf = append(r.buf, bytes.Trim(line, " \t")...)
	}
	return r.buf, nil
}

func (r *artifactMultipartHeaderReader) skipSpace() int {
	n := 0
	for {
		c, err := r.reader.ReadByte()
		if err != nil {
			break
		}
		if c != ' ' && c != '\t' {
			_ = r.reader.UnreadByte()
			break
		}
		n++
	}
	return n
}

func (r *artifactMultipartHeaderReader) upcomingHeaderKeys() (n int) {
	_, _ = r.reader.Peek(1)
	size := r.reader.Buffered()
	if size == 0 {
		return 0
	}
	peek, _ := r.reader.Peek(size)
	for len(peek) > 0 && n < 1000 {
		var line []byte
		line, peek, _ = bytes.Cut(peek, []byte{'\n'})
		if len(line) == 0 || len(line) == 1 && line[0] == '\r' {
			break
		}
		if line[0] == ' ' || line[0] == '\t' {
			continue
		}
		n++
	}
	return n
}

func artifactMultipartHeaderKey(name []byte) (string, bool) {
	if len(name) == 0 {
		return "", false
	}
	for _, c := range name {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			strings.IndexByte("!#$%&'*+-.^_`|~ ", c) >= 0 {
			continue
		}
		return "", false
	}
	return textproto.CanonicalMIMEHeaderKey(string(name)), true
}
