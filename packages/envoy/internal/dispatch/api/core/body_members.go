package core

import (
	"bytes"
	"encoding/json"
	"io"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// BodyMember is one member of a JSON object as its sender wrote it: its name as JSON reads it, its
// value, and the bytes of the object from Start to End that hold both.
type BodyMember struct {
	Name       string          `json:"-" dispatch:"private"`
	Value      json.RawMessage `json:"-" dispatch:"private"`
	Start, End int             `json:"-" dispatch:"private"`
}

// Sent reports whether the member holds a value: the decoder takes a null as a member that is not
// there.
func (member BodyMember) Sent() bool { return string(member.Value) != "null" }

// BodyMembers are the members of the JSON object data in the order of the bytes, a name that
// stands there twice included.
func BodyMembers(data []byte) ([]BodyMember, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil {
		return nil, InvalidJSONBody(err)
	}
	if opening != json.Delim('{') {
		return nil, Errorf(apicode.InvalidJSON, "invalid JSON body: it is no JSON object")
	}
	var members []BodyMember
	for decoder.More() {
		before := int(decoder.InputOffset())
		name, err := decoder.Token()
		if err != nil {
			return nil, InvalidJSONBody(err)
		}
		member := BodyMember{Name: name.(string), Start: before + bytes.IndexByte(data[before:], '"')}
		if err := decoder.Decode(&member.Value); err != nil {
			return nil, InvalidJSONBody(err)
		}
		member.End = int(decoder.InputOffset())
		members = append(members, member)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, InvalidJSONBody(err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, Errorf(apicode.InvalidJSON, "invalid JSON body: it holds more than one JSON value")
	}
	return members, nil
}

// WithoutMembers is data without the members that names holds, and the rest of it byte for byte: a
// member goes with the comma and the space behind it, and the last one with those before it. So a
// body of one line, and one with an indent, is left as a sender writes it who never named them.
// What is left takes the room of its own length, and not that of data.
func WithoutMembers(data []byte, members []BodyMember, names []string) []byte {
	var kept []int
	for at, member := range members {
		if !slices.Contains(names, member.Name) {
			kept = append(kept, at)
		}
	}
	if len(kept) == len(members) {
		return data
	}
	left := append(make([]byte, 0, len(data)), data[:members[0].Start]...)
	for place, at := range kept {
		left = append(left, data[members[at].Start:members[at].End]...)
		if place < len(kept)-1 {
			left = append(left, data[members[at].End:members[at+1].Start]...)
		}
	}
	return slices.Clone(append(left, data[members[len(members)-1].End:]...))
}

// WithoutParameters is the query raw without the parameters that names holds, and the rest of it
// byte for byte.
func WithoutParameters(raw string, names []string) string {
	kept := slices.DeleteFunc(strings.Split(raw, "&"), func(parameter string) bool {
		name, _, _ := strings.Cut(parameter, "=")
		name, err := url.QueryUnescape(name)
		return err == nil && slices.Contains(names, name)
	})
	return strings.Join(kept, "&")
}
