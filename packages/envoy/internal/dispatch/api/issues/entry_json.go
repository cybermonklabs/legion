package issues

import (
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"
)

type entryJSON struct {
	out []byte
	err error
}

func (w *entryJSON) refuse(err error) {
	if w.err == nil {
		w.err = err
	}
}

func (w *entryJSON) time(at time.Time) {
	if year := at.Year(); year < 0 || year > 9999 {
		w.refuse(errors.New("Time.MarshalJSON: year outside of range [0,9999]"))
		return
	}
	if _, offset := at.Zone(); offset <= -24*3600 || offset >= 24*3600 {
		w.refuse(errors.New("Time.MarshalJSON: timezone hour outside of range [0,23]"))
		return
	}
	w.out = append(at.AppendFormat(append(w.out, '"'), time.RFC3339Nano), '"')
}

func (w *entryJSON) moment(at *time.Time) {
	if at == nil {
		w.out = append(w.out, "null"...)
		return
	}
	w.time(*at)
}

func appendJSONString(out []byte, s string) []byte {
	for index := range len(s) {
		if c := s[index]; c < ' ' || c >= utf8.RuneSelf || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			quoted, _ := json.Marshal(s)
			return append(out, quoted...)
		}
	}
	return append(append(append(out, '"'), s...), '"')
}
