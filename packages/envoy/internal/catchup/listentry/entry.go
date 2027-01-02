// Package listentry defines the stored list entries shared by the read service and fan-out.
package listentry

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// The four headers bind one writing and its running order to the physical log condition.
const (
	HeaderWrite       = "Envoy-List-Write"
	HeaderCount       = "Envoy-List-Count"
	HeaderWriteBefore = "Envoy-List-Write-Before"
	HeaderBefore      = "Envoy-List-Before"
)

// Kind distinguishes a list from the three ways its last entry may end or hand over mail.
type Kind uint8

// An entry's kind comes from its stored body, not its outer subject or stream sequence.
const (
	OwnList Kind = iota
	OwnEnd
	MoveEnd
	Handover
)

// Entry excludes the subject, stream sequence and stored time, which the outer message supplies.
// Count is a running number, Before a physical log sequence, and WriteBefore an entry identity.
type Entry struct {
	Write       string
	Count       uint64
	WriteBefore string
	Before      uint64
	List        List
}

// Kind returns the body's stored meaning without reconciling it against any other entry.
func (e Entry) Kind() Kind {
	if e.List.Handover != nil {
		return Handover
	}
	switch e.List.Ended {
	case "session":
		return OwnEnd
	case "move":
		return MoveEnd
	default:
		return OwnList
	}
}

// Decode reads a stored entry from a consumer's headers and message body.
func Decode(header map[string][]string, body []byte) (Entry, error) {
	var entry Entry
	var err error
	if entry.Write, err = one(header, HeaderWrite, true); err != nil {
		return Entry{}, err
	}
	if entry.WriteBefore, err = one(header, HeaderWriteBefore, false); err != nil {
		return Entry{}, err
	}
	count, err := one(header, HeaderCount, true)
	if err != nil {
		return Entry{}, err
	}
	before, err := one(header, HeaderBefore, true)
	if err != nil {
		return Entry{}, err
	}
	if entry.Count, err = number(count, false); err != nil {
		return Entry{}, fmt.Errorf("listentry: %s: %w", HeaderCount, err)
	}
	if entry.Before, err = number(before, true); err != nil {
		return Entry{}, fmt.Errorf("listentry: %s: %w", HeaderBefore, err)
	}
	if !ValidWrite(entry.Write) || (entry.WriteBefore != "" && !ValidWrite(entry.WriteBefore)) {
		return Entry{}, errors.New("listentry: a write id is not 32 lowercase hexadecimal digits")
	}
	if (entry.Before == 0) != (entry.WriteBefore == "") {
		return Entry{}, errors.New("listentry: the predecessor number and identity must both be present or both absent")
	}
	entry.List, err = DecodeList(body)
	if err != nil {
		return Entry{}, err
	}
	return entry, nil
}

// Encode writes the entry's meaningful header values and its complete JSON body.
func Encode(entry Entry) (map[string][]string, []byte, error) {
	header := map[string][]string{
		HeaderWrite:  {entry.Write},
		HeaderCount:  {strconv.FormatUint(entry.Count, 10)},
		HeaderBefore: {strconv.FormatUint(entry.Before, 10)},
	}
	if entry.WriteBefore != "" {
		header[HeaderWriteBefore] = []string{entry.WriteBefore}
	}
	body, err := EncodeList(entry.List)
	if err != nil {
		return nil, nil, err
	}
	if _, err := Decode(header, body); err != nil {
		return nil, nil, err
	}
	return header, body, nil
}

// WriteOf gives the write id of a message on a session's list subject, and "" for every other message, since any agent can
// set the header on mail of its own.
func WriteOf(subject string, header map[string][]string) string {
	if !strings.HasPrefix(subject, native.SessionListPrefix) {
		return ""
	}
	write, err := one(header, HeaderWrite, true)
	if err != nil {
		return ""
	}
	return write
}

func one(header map[string][]string, name string, required bool) (string, error) {
	var value string
	seen := false
	for key, values := range header {
		if !strings.EqualFold(key, name) {
			continue
		}
		if seen || len(values) != 1 || values[0] == "" {
			return "", fmt.Errorf("listentry: %s must have exactly one nonempty value", name)
		}
		seen, value = true, values[0]
	}
	if required && !seen {
		return "", fmt.Errorf("listentry: %s is missing", name)
	}
	return value, nil
}

// ValidWrite reports whether value is the stored form of a random writing identity.
func ValidWrite(value string) bool {
	return len(value) == 32 && strings.Trim(value, "0123456789abcdef") == ""
}

func number(value string, zero bool) (uint64, error) {
	if value == "" || (len(value) > 1 && value[0] == '0') || strings.Trim(value, "0123456789") != "" {
		return 0, fmt.Errorf("%q is not a canonical decimal number", value)
	}
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil || n > native.JSONSequenceMax || (!zero && n == 0) {
		return 0, fmt.Errorf("%q is outside the stored number range", value)
	}
	return n, nil
}
