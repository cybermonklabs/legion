package contracts

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"
)

// decodeBody decodes raw, a webhook delivery's body or one object a REST listing holds, into the
// struct body points to: the fields its reader reads, and no others. A field sent as another JSON
// type than its struct field's is read as one left out, its zero value, as the normalizer read a
// field of the wrong type when it decoded a body into a map, so one malformed field never refuses a
// delivery whole (encoding/json skips such a field and decodes the rest, and the error it then
// answers names the field). What decodeBody refuses is raw that is no JSON, and JSON whose value is
// neither an object nor null, which no field names.
func decodeBody(raw []byte, body any) error {
	err := json.Unmarshal(raw, body)
	var mismatch *json.UnmarshalTypeError
	if errors.As(err, &mismatch) && mismatch.Field != "" {
		return nil
	}
	return err
}

// GithubNumber is a field GitHub writes as a number -- an id, a pull request's number, a line -- as
// the body carried it: a JSON number, a string, a boolean, or another value, which reads as none. It
// keeps the JSON number's value as encoding/json decodes one into a float64, so a field reads as it
// read when the body was decoded into a map, and it never refuses the body it is in.
type GithubNumber struct {
	kind  githubNumberKind
	value float64
	text  string
}

type githubNumberKind uint8

const (
	githubNumberNone githubNumberKind = iota
	githubNumberFloat
	githubNumberString
	githubNumberBool
	// githubNumberOther is an object or an array, which names no number; text holds its JSON.
	githubNumberOther
)

// UnmarshalJSON reads one JSON value of any type, and refuses none.
func (n *GithubNumber) UnmarshalJSON(raw []byte) error {
	*n = GithubNumber{}
	if len(raw) == 0 {
		return nil
	}
	switch raw[0] {
	case '"':
		if json.Unmarshal(raw, &n.text) == nil {
			n.kind = githubNumberString
		}
	case 't', 'f':
		n.kind, n.text = githubNumberBool, string(raw)
	case 'n':
	case '{', '[':
		n.kind, n.text = githubNumberOther, string(raw)
	default:
		if value, err := strconv.ParseFloat(string(raw), 64); err == nil {
			n.kind, n.value = githubNumberFloat, value
		}
	}
	return nil
}

// MarshalJSON writes the value the field held, so a body decoded into its struct and encoded again
// decodes to the same field.
func (n GithubNumber) MarshalJSON() ([]byte, error) {
	switch n.kind {
	case githubNumberFloat:
		return strconv.AppendFloat(nil, n.value, 'g', -1, 64), nil
	case githubNumberString:
		return json.Marshal(n.text)
	case githubNumberBool, githubNumberOther:
		return []byte(n.text), nil
	}
	return []byte("null"), nil
}

// Whole is the field as a whole number at or above 0, in decimal digits: a JSON number with no
// fraction (written without an exponent, so a large id reads whole) or a string of decimal digits
// alone, and "" for any other value. A pull request's or an issue's number is read this way, so a
// fractional or negative number names none.
func (n GithubNumber) Whole() string {
	switch n.kind {
	case githubNumberFloat:
		if n.value < 0 || n.value != math.Trunc(n.value) {
			return ""
		}
		return strconv.FormatFloat(n.value, 'f', -1, 64)
	case githubNumberString:
		if n.text == "" {
			return ""
		}
		for _, digit := range n.text {
			if digit < '0' || digit > '9' {
				return ""
			}
		}
		return n.text
	}
	return ""
}

// Text is the field as a payload writes it: a whole JSON number in decimal digits (never in
// scientific notation, so a run's id reads as GitHub wrote it), any other number as Go's shortest
// form, a string as it is, a boolean as true or false, and "" for a field the body left out, wrote
// null, or wrote as an object or an array.
func (n GithubNumber) Text() string {
	switch n.kind {
	case githubNumberFloat:
		if n.value == math.Trunc(n.value) {
			return strconv.FormatFloat(n.value, 'f', -1, 64)
		}
		return strconv.FormatFloat(n.value, 'g', -1, 64)
	case githubNumberString, githubNumberBool:
		return n.text
	}
	return ""
}

// decodedText is the field as GitHub's CI subjects write it (githubCIDeliveryOf): Text, but an
// object or an array as Go's %v writes its decoded value, so a malformed id in a marker or a
// summary still names what the body held.
func (n GithubNumber) decodedText() string {
	if n.kind != githubNumberOther {
		return n.Text()
	}
	var value any
	if json.Unmarshal([]byte(n.text), &value) != nil {
		return ""
	}
	return fmt.Sprint(value)
}

// Positive is the field as a whole number above 0 (Whole), and 0 where it is none or does not fit
// a uint64.
func (n GithubNumber) Positive() uint64 {
	id, err := strconv.ParseUint(n.Whole(), 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// GithubTime is a time GitHub writes as RFC 3339 text or, as a push event writes
// repository.pushed_at, as a JSON number of Unix seconds: text as the body carried it, and seconds
// as RFC 3339 in UTC, as the normalizer read such a field when it decoded a body into a map. Any
// other value reads as none, and it never refuses the body it is in. It is a string, so a body
// decoded into its struct and encoded again decodes to the same field.
type GithubTime string

// UnmarshalJSON reads one JSON value of any type, and refuses none.
func (t *GithubTime) UnmarshalJSON(raw []byte) error {
	*t = ""
	var text string
	if json.Unmarshal(raw, &text) == nil {
		*t = GithubTime(text)
		return nil
	}
	var seconds float64
	if json.Unmarshal(raw, &seconds) == nil {
		*t = GithubTime(time.Unix(int64(seconds), 0).UTC().Format(time.RFC3339))
	}
	return nil
}

// jsonPresent says a body carried a value under its key, any value but null, as a map's read of
// the key found one.
type jsonPresent bool

// UnmarshalJSON reads one JSON value of any type, and refuses none.
func (p *jsonPresent) UnmarshalJSON(raw []byte) error {
	*p = string(raw) != "null"
	return nil
}

// MarshalJSON writes a present value as an empty object and an absent one as null, which decode to
// the same jsonPresent.
func (p jsonPresent) MarshalJSON() ([]byte, error) {
	if p {
		return []byte("{}"), nil
	}
	return []byte("null"), nil
}
