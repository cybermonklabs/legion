package archivecheck_test

import (
	"strings"
	"testing"
	"time"
)

func TestCompareTTLRawHeaderSemantics(t *testing.T) {
	for _, row := range []struct {
		name    string
		headers string
		absent  bool
		invalid bool
	}{
		{name: "no headers"},
		{name: "exact key", headers: "NATS/1.0\r\nNats-TTL: 1\r\n\r\n", absent: true},
		{name: "ASCII spaces after colon", headers: "NATS/1.0\r\nNats-TTL:    1\r\n\r\n", absent: true},
		{name: "no space after colon", headers: "NATS/1.0\r\nNats-TTL:1\r\n\r\n", absent: true},
		{name: "case sensitive name", headers: "NATS/1.0\r\nnats-ttl: 1\r\n\r\n"},
		{name: "uppercase name ignored", headers: "NATS/1.0\r\nNATS-TTL: 1\r\n\r\n"},
		{name: "CRLF before key required", headers: "Nats-TTL: 1\r\n\r\n"},
		{name: "LF alone ignored", headers: "NATS/1.0\nNats-TTL: 1\r\n\r\n"},
		{name: "space before colon ignored", headers: "NATS/1.0\r\nNats-TTL : 1\r\n\r\n"},
		{name: "key suffix ignored", headers: "NATS/1.0\r\nNats-TTL-Other: 1\r\n\r\n"},
		{name: "key prefix ignored", headers: "NATS/1.0\r\nX-Nats-TTL: 1\r\n\r\n"},
		{name: "lookup continues after non-key match", headers: "NATS/1.0\r\nX-Nats-TTL: 9\r\nNats-TTL: 1\r\n\r\n", absent: true},
		{name: "first duplicate controls", headers: "NATS/1.0\r\nNats-TTL: 3\r\nNats-TTL: 1\r\n\r\n"},
		{name: "empty first duplicate controls", headers: "NATS/1.0\r\nNats-TTL: \r\nNats-TTL: 1\r\n\r\n"},
		{name: "empty value", headers: "NATS/1.0\r\nNats-TTL:\r\n\r\n"},
		{name: "unterminated value follows server lookup", headers: "NATS/1.0\r\nNats-TTL: 1", absent: true},
		{name: "tab not trimmed", headers: "NATS/1.0\r\nNats-TTL:\t1\r\n\r\n", invalid: true},
		{name: "trailing space not trimmed", headers: "NATS/1.0\r\nNats-TTL: 1 \r\n\r\n", invalid: true},
		{name: "trailing tab not trimmed", headers: "NATS/1.0\r\nNats-TTL: 1\t\r\n\r\n", invalid: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := message(1, row.headers, "payload")
			restored := snapshot(1, entry)
			if row.absent {
				restored = snapshot(1)
			}
			got, err := compare(t, snapshot(1, entry), restored, policy())
			if row.invalid {
				requireFailure(t, got, err, "invalid Nats-TTL")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (got.Expired == 1) != row.absent {
				t.Fatalf("wrong raw-header classification: %+v", got)
			}
		})
	}
}

func TestCompareTTLValueGrammar(t *testing.T) {
	for _, row := range []struct {
		name    string
		value   string
		absent  bool
		invalid bool
	}{
		{name: "seconds", value: "1", absent: true},
		{name: "duration", value: "1s", absent: true},
		{name: "duration plus sign", value: "+1s", absent: true},
		{name: "milliseconds", value: "1000ms", absent: true},
		{name: "whole seconds truncation", value: "1.999999999s", absent: true},
		{name: "future duration", value: "3s"},
		{name: "future integer", value: "3"},
		{name: "never", value: "never"},
		{name: "mixed case never", value: "NeVeR"},
		{name: "integer leading zero", value: "01", absent: true},
		{name: "zero integer fallback", value: "00"},
		{name: "literal zero takes duration path", value: "0", invalid: true},
		{name: "zero duration", value: "0s", invalid: true},
		{name: "subsecond duration", value: "999ms", invalid: true},
		{name: "negative duration", value: "-1s", invalid: true},
		{name: "negative integer", value: "-1", invalid: true},
		{name: "plus integer is not digit only", value: "+1", invalid: true},
		{name: "fraction without unit", value: "1.5", invalid: true},
		{name: "exponent is not decimal digits", value: "1e1", invalid: true},
		{name: "never suffix", value: "never ", invalid: true},
		{name: "invalid header content is not printed", value: "credential-like-value", invalid: true},
		{name: "negative accumulated integer", value: "9223372036854775808", invalid: true},
		{name: "largest positive integer", value: "9223372036854775807"},
		{name: "upstream integer wrap to one", value: "18446744073709551617", absent: true},
		{name: "upstream integer wrap to zero", value: "18446744073709551616"},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := message(1, "NATS/1.0\r\nNats-TTL: "+row.value+"\r\n\r\n", "payload")
			restored := snapshot(1, entry)
			if row.absent {
				restored = snapshot(1)
			}
			got, err := compare(t, snapshot(1, entry), restored, policy())
			if row.invalid {
				requireFailure(t, got, err, "invalid Nats-TTL")
				if strings.Contains(err.Error(), row.value) {
					t.Fatalf("TTL error exposed its invalid header value: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (got.Expired == 1) != row.absent {
				t.Fatalf("wrong TTL classification: %+v", got)
			}
		})
	}
}

func TestCompareNeverOverridesMaxAge(t *testing.T) {
	for _, row := range []struct {
		name   string
		ttl    string
		maxAge time.Duration
		absent bool
	}{
		{"MaxAge only", "", time.Second, true},
		{"MaxAge first", "Nats-TTL: 5s\r\n", time.Second, true},
		{"TTL first", "Nats-TTL: 1s\r\n", 5 * time.Second, true},
		{"never ignores MaxAge", "Nats-TTL: never\r\n", time.Nanosecond, false},
		{"mixed case never ignores MaxAge", "Nats-TTL: NeVeR\r\n", time.Nanosecond, false},
		{"neither deadline", "", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := message(1, "NATS/1.0\r\n"+row.ttl+"\r\n", "payload")
			p := policy()
			p.MaxAge = row.maxAge
			restored := snapshot(1, entry)
			if row.absent {
				restored = snapshot(1)
			}
			got, err := compare(t, snapshot(1, entry), restored, p)
			if err != nil {
				t.Fatal(err)
			}
			if (got.Expired == 1) != row.absent {
				t.Fatalf("wrong effective deadline: %+v", got)
			}
			if !row.absent {
				got, err := compare(t, snapshot(1, entry), snapshot(1), p)
				requireFailure(t, got, err, "missing unexpired")
			}
		})
	}
}

func TestCompareDeadlineNanosecondBoundaries(t *testing.T) {
	for _, row := range []struct {
		name   string
		ttl    string
		maxAge time.Duration
	}{
		{"TTL", "Nats-TTL: 1s\r\n", 0},
		{"MaxAge", "", time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := message(1, "NATS/1.0\r\n"+row.ttl+"\r\n", "payload")
			for _, delta := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
				p := policy()
				p.MustBeAbsentThrough = recordTime.Add(time.Second + delta)
				p.MustBePresentAfter = p.MustBeAbsentThrough
				p.MaxAge = row.maxAge
				restored := snapshot(1)
				if delta < 0 {
					restored = snapshot(1, entry)
				}
				got, err := compare(t, snapshot(1, entry), restored, p)
				if err != nil {
					t.Fatal(err)
				}
				if got.InWindow != 0 || (got.Expired == 1) != (delta >= 0) {
					t.Fatalf("wrong classification at delta %v: %+v", delta, got)
				}
			}
		})
	}
}
