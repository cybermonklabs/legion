package cipheraddr

import (
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

type Address struct {
	raw *string
}

func New(raw string) Address {
	if raw == "" {
		return Address{}
	}
	return Address{&raw}
}

func (a Address) Raw() string {
	if a.raw == nil {
		return ""
	}
	return *a.raw
}

func (a Address) Empty() bool { return a.raw == nil }

func (a Address) Clean() bool { return redact.Clean(a.Raw()) }

const WordsNotPrinted = "(not printed: the broker's address is not clean)"

func (a Address) Words(text string) string {
	if a.Clean() {
		return redact.OneLine(text)
	}
	return WordsNotPrinted
}

func (a Address) String() string { return redact.URL(a.Raw()) }

func (a Address) Format(f fmt.State, verb rune) {
	fmt.Fprintf(f, fmt.FormatString(f, verb), a.String())
}

func (a Address) LogValue() slog.Value { return slog.StringValue(a.String()) }

func (a Address) Call(callURL string) string { return redact.Call(a.Raw(), callURL) }

func (a Address) Error(err error) error { return redact.Error(err, a.Raw()) }

func (a Address) Cause(err error) error { return redact.Cause(err, a.Raw()) }

func (a Address) Named(err error, name string) error { return redact.Named(err, a.Raw(), name) }
