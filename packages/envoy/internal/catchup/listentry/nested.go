package listentry

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/catchup/jsonobject"
)

func nestedFields(body []byte, value any, names ...string) (map[string]json.RawMessage, error) {
	fields, err := jsonobject.DecodeInto(body, value)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		delete(fields, name)
	}
	return fields, nil
}

func nestedJSON(extra map[string]json.RawMessage, value any) ([]byte, error) {
	body, err := jsonobject.Value(value)
	if err != nil {
		return nil, err
	}
	fields, err := jsonobject.Decode(body)
	if err != nil {
		return nil, err
	}
	jsonobject.Merge(fields, extra)
	return jsonobject.Encode(fields)
}

func checkIdentity(fields map[string]json.RawMessage, name, value string) error {
	if _, present := fields[name]; present && !ValidWrite(value) {
		return fmt.Errorf("listentry: %s is not 32 lowercase hexadecimal digits", name)
	}
	return nil
}

// UnmarshalJSON retains fields from newer writers of a move's log position.
func (p *Position) UnmarshalJSON(body []byte) (err error) {
	type plain Position
	p.extra, err = nestedFields(body, (*plain)(p), "log_id", "log_seq")
	return err
}

// MarshalJSON keeps newer fields when a move's list is renewed.
func (p Position) MarshalJSON() ([]byte, error) {
	type plain Position
	return nestedJSON(p.extra, plain(p))
}

// UnmarshalJSON retains fields from newer writers of waiting topics.
func (w *Waiting) UnmarshalJSON(body []byte) (err error) {
	type plain Waiting
	w.extra, err = nestedFields(body, (*plain)(w), "since", "topics")
	return err
}

// MarshalJSON keeps newer fields when waiting topics are written again.
func (w Waiting) MarshalJSON() ([]byte, error) {
	type plain Waiting
	return nestedJSON(w.extra, plain(w))
}

// UnmarshalJSON retains fields from newer writers of a handover. It refuses a zero or null of_list and
// a null of_write, which OfList and OfWrite alone would show as absent.
func (h *HandoverTo) UnmarshalJSON(body []byte) error {
	type plain HandoverTo
	fields, err := nestedFields(body, (*plain)(h), "to", "since", "own_end")
	if err != nil {
		return err
	}
	if _, present := fields["of_list"]; present && h.OfList == 0 {
		return errors.New("listentry: a stored of_list is zero or null")
	}
	if err := checkIdentity(fields, "of_write", h.OfWrite); err != nil {
		return err
	}
	delete(fields, "of_list")
	delete(fields, "of_write")
	h.extra = fields
	return nil
}

// MarshalJSON keeps newer fields when a handover is renewed or written back.
func (h HandoverTo) MarshalJSON() ([]byte, error) {
	type plain HandoverTo
	return nestedJSON(h.extra, plain(h))
}

// UnmarshalJSON retains fields from newer writers of returned projects.
func (c *CameBack) UnmarshalJSON(body []byte) (err error) {
	type plain CameBack
	c.extra, err = nestedFields(body, (*plain)(c), "after", "projects", "others")
	return err
}

// MarshalJSON keeps newer fields when returned projects are carried onto another entry.
func (c CameBack) MarshalJSON() ([]byte, error) {
	type plain CameBack
	return nestedJSON(c.extra, plain(c))
}
