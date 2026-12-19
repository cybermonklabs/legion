package main

import (
	"bufio"
	"io"
	"strconv"
	"strings"
)

// natsClientOp is one NATS protocol operation a client sent, or a server sent a client, as a
// relay between them reads it (readNATSClientOp, readNATSServerOp): line is the operation's line,
// with its line ending, fields are the line's whitespace-separated words, and payload is the bytes
// that follow a publish's or a delivered message's line, its own line ending included. bytes is
// what a relay writes on to the other side to pass the operation through.
type natsClientOp struct {
	line    []byte
	fields  []string
	payload []byte
}

// readNATSClientOp reads one whole client operation from reader. It reads the payload of a publish
// (PUB and HPUB, whose last field is its byte count) as well, so the next read starts at the next
// operation and a relay never passes half a publish on. Every other operation is its line alone,
// whatever it is: a relay that only judges publishes needs no more of the protocol than that.
func readNATSClientOp(reader *bufio.Reader) (natsClientOp, error) {
	return readNATSOp(reader, natsClientOp.publishes)
}

// readNATSServerOp reads one whole server operation from reader, as readNATSClientOp reads a
// client's: a message the server delivers (MSG and HMSG, whose last field is its byte count) with
// its payload, and every other operation as its line alone.
func readNATSServerOp(reader *bufio.Reader) (natsClientOp, error) {
	return readNATSOp(reader, natsClientOp.delivers)
}

// readNATSOp reads one operation from reader, with the payload its last field counts when
// carries says the operation has one.
func readNATSOp(reader *bufio.Reader, carries func(natsClientOp) bool) (natsClientOp, error) {
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return natsClientOp{}, err
	}
	op := natsClientOp{line: line, fields: strings.Fields(string(line))}
	if !carries(op) {
		return op, nil
	}
	size, err := strconv.Atoi(op.fields[len(op.fields)-1])
	if err != nil {
		return natsClientOp{}, err
	}
	op.payload = make([]byte, size+len("\r\n"))
	if _, err := io.ReadFull(reader, op.payload); err != nil {
		return natsClientOp{}, err
	}
	return op, nil
}

// publishes reports whether the operation is a publish, whose subject is its second field.
func (o natsClientOp) publishes() bool {
	return len(o.fields) >= 3 && (strings.EqualFold(o.fields[0], "PUB") || strings.EqualFold(o.fields[0], "HPUB"))
}

// delivers reports whether the operation is a message the server delivers to a client, whose
// subject is its second field.
func (o natsClientOp) delivers() bool {
	return len(o.fields) >= 4 && (strings.EqualFold(o.fields[0], "MSG") || strings.EqualFold(o.fields[0], "HMSG"))
}

// subject is the subject a publish or a delivered message names, and empty for every other
// operation.
func (o natsClientOp) subject() string {
	if !o.publishes() && !o.delivers() {
		return ""
	}
	return o.fields[1]
}

// reply is the reply subject a publish names, and empty for a publish that names none and for
// every other operation: PUB <subject> [reply] <size> and HPUB <subject> [reply] <header size>
// <total size>.
func (o natsClientOp) reply() string {
	switch {
	case !o.publishes():
		return ""
	case strings.EqualFold(o.fields[0], "PUB") && len(o.fields) == 4, strings.EqualFold(o.fields[0], "HPUB") && len(o.fields) == 5:
		return o.fields[2]
	}
	return ""
}

// body is a publish's data, without HPUB headers or the protocol's trailing CRLF.
// Invalid header lengths return no body, so they cannot produce a forcing witness.
func (o natsClientOp) body() []byte {
	if !o.publishes() || len(o.payload) < 2 {
		return nil
	}
	data := o.payload[:len(o.payload)-2]
	if strings.EqualFold(o.fields[0], "HPUB") {
		if len(o.fields) < 4 {
			return nil
		}
		headers, err := strconv.Atoi(o.fields[len(o.fields)-2])
		if err != nil || headers < 0 || headers > len(data) {
			return nil
		}
		data = data[headers:]
	}
	return data
}

// bytes is the whole operation as its sender sent it.
func (o natsClientOp) bytes() []byte {
	return append(o.line, o.payload...)
}
