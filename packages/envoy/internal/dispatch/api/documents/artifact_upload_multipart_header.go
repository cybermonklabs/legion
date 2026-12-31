// Copyright 2010 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in artifact_upload_multipart_LICENSE.

package documents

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

func readArtifactMultipartHeader(reader *bufio.Reader, memory int64, counts *artifactMultipartCount) (textproto.MIMEHeader, int64, error) {
	if memory < 0 {
		return nil, 0, multipart.ErrMessageTooLarge
	}
	r := artifactMultipartHeaderReader{reader: reader}
	header := make(textproto.MIMEHeader)
	size := int64(400)
	var transferSize int64
	if peek, err := reader.Peek(1); err == nil && (peek[0] == ' ' || peek[0] == '\t') {
		line, err := r.readLine(80)
		if err != nil {
			return header, 0, err
		}
		return header, 0, textproto.ProtocolError(fmt.Sprintf("malformed MIME header initial line: %q", line))
	}
	for {
		line, err := r.readContinuedLine(memory)
		if len(line) == 0 {
			if err == nil && counts != nil {
				err = counts.endHeaders()
			}
			if strings.EqualFold(header.Get("Content-Transfer-Encoding"), "quoted-printable") {
				size -= transferSize
			}
			return header, size, err
		}
		name, value, found := bytes.Cut(line, []byte{':'})
		if !found {
			return header, 0, textproto.ProtocolError(fmt.Sprintf("malformed MIME header line: %q", line))
		}
		key, ok := artifactMultipartHeaderKey(name)
		if !ok {
			return header, 0, textproto.ProtocolError(fmt.Sprintf("malformed MIME header line: %q", line))
		}
		for _, c := range value {
			if c != '\t' && (c < ' ' || c == 0x7f) {
				return header, 0, textproto.ProtocolError(fmt.Sprintf("malformed MIME header line: %q", line))
			}
		}
		if counts != nil {
			next := byte('\r')
			if peek, _ := reader.Peek(1); len(peek) > 0 && peek[0] != '\n' {
				next = peek[0]
			}
			if err := counts.header(line, next); err != nil {
				return header, 0, err
			}
		}
		value = bytes.TrimLeft(value, " \t")
		_, present := header[key]
		charge := int64(len(value))
		if !present {
			charge += int64(len(key)) + 200
		}
		memory -= charge
		if memory < 0 {
			return header, 0, multipart.ErrMessageTooLarge
		}
		size += charge
		if key == "Content-Transfer-Encoding" {
			transferSize += charge
		}
		if !present {
			header[key] = []string{string(value)}
		}
		if err != nil {
			return header, 0, err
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
	key := textproto.CanonicalMIMEHeaderKey(string(name))
	copy(name, key)
	return key, true
}
