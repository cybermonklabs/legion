package listentry

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
)

func checkIdentity(fields map[string]json.RawMessage, name, value string) error {
	if _, present := fields[name]; present && !ValidWrite(value) {
		return fmt.Errorf("listentry: %s is not 32 lowercase hexadecimal digits", name)
	}
	return nil
}

// UnmarshalJSON retains fields from newer writers of a move's log position.
func (p *Position) UnmarshalJSON(body []byte) (err error) {
	type plain Position
	p.extra, err = jsonobject.DecodeInto(body, (*plain)(p))
	return err
}

// MarshalJSON keeps newer fields when a move's list is renewed.
func (p Position) MarshalJSON() ([]byte, error) {
	type plain Position
	return jsonobject.EncodeFrom(p.extra, plain(p))
}

// UnmarshalJSON retains fields from newer writers of waiting topics.
func (w *Waiting) UnmarshalJSON(body []byte) (err error) {
	type plain Waiting
	w.extra, err = jsonobject.DecodeInto(body, (*plain)(w))
	return err
}

// MarshalJSON keeps newer fields when waiting topics are written again.
func (w Waiting) MarshalJSON() ([]byte, error) {
	type plain Waiting
	return jsonobject.EncodeFrom(w.extra, plain(w))
}

// UnmarshalJSON retains fields from newer writers of a handover. It refuses a zero or null of_list and
// a null of_write, which OfList and OfWrite alone would show as absent.
func (h *HandoverTo) UnmarshalJSON(body []byte) error {
	type plain HandoverTo
	fields, err := jsonobject.DecodeInto(body, (*plain)(h))
	if err != nil {
		return err
	}
	if _, present := fields["of_list"]; present && h.OfList == 0 {
		return errors.New("listentry: a stored of_list is zero or null")
	}
	if err := checkIdentity(fields, "of_write", h.OfWrite); err != nil {
		return err
	}
	h.extra = fields
	return nil
}

// MarshalJSON keeps newer fields when a handover is renewed or written back.
func (h HandoverTo) MarshalJSON() ([]byte, error) {
	type plain HandoverTo
	return jsonobject.EncodeFrom(h.extra, plain(h))
}

// UnmarshalJSON retains fields from newer writers of returned projects.
func (c *CameBack) UnmarshalJSON(body []byte) (err error) {
	type plain CameBack
	c.extra, err = jsonobject.DecodeInto(body, (*plain)(c))
	return err
}

// MarshalJSON keeps newer fields when returned projects are carried onto another entry.
func (c CameBack) MarshalJSON() ([]byte, error) {
	type plain CameBack
	return jsonobject.EncodeFrom(c.extra, plain(c))
}
