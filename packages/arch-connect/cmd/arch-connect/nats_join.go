package main

import (
	"fmt"
	"slices"
	"strings"
)

func joinNATSRows(rows []row, registrationRows map[int]bool, captures map[string]*natsCapture, opened map[int][]via) {
	for i := range rows {
		producer := &rows[i]
		var ends []end
		var evidence, uncaptured []string
		for j, consumer := range rows {
			if i == j || registrationRows[j] {
				continue
			}
			for _, out := range producer.Via {
				in, matched := natsMatchingVia(out, consumer.Via)
				if !matched {
					in, matched = natsMatchingVia(out, opened[j])
				}
				if !matched {
					continue
				}
				if c := captures[in.Store]; in.Medium == "jetstream" && in.Store != "" && c.decides() && !c.takes(out.Name) {
					uncaptured = append(uncaptured, c.missing(in.Store, out.Name)+fmt.Sprintf(", so the consumer at %s:%d, filter %s, does not read it", consumer.From[0].File, consumer.From[0].Line, in.Name))
					continue
				}
				at := consumer.From[0]
				if in.Medium == "nats-kv" {
					ends = append(ends, at)
				} else if received, ok := consumer.To.([]end); ok {
					ends = append(ends, received...)
				} else if at.Subscriber != "" {
					at.Subscriber = ""
					ends = append(ends, at)
				} else {
					continue
				}
				evidence = append(evidence, fmt.Sprintf("%s at %s:%d:%d", in.Name, at.File, at.Line, at.Col))
				break
			}
		}
		if len(ends) == 0 {
			if _, open := producer.To.(openEnd); open && len(uncaptured) > 0 {
				producer.To = openEnd{strings.Join(natsUniqueSorted(uncaptured), "; ")}
			}
			continue
		}
		slices.SortStableFunc(ends, func(a, b end) int {
			if stableEndLess(a, b) {
				return -1
			}
			if stableEndLess(b, a) {
				return 1
			}
			return 0
		})
		slices.Sort(evidence)
		producer.To = ends
		producer.Join = join{"constant", producer.Join.Detail + "; compiled filters cover the send: " + strings.Join(evidence, ", ")}
	}
}

func natsMatchingVia(out via, candidates []via) (via, bool) {
	if out.Open != "" || out.Name == "" {
		return via{}, false
	}
	for _, in := range candidates {
		if in.Open != "" || in.Name == "" || (out.Store != "" && in.Store != "" && out.Store != in.Store) {
			continue
		}
		if strings.HasPrefix(in.Name, "$JS.API.") {
			continue
		}
		var same bool
		if out.Medium == "nats-kv" {
			same = out.Role == "write" && in.Medium == "nats-kv" && out.Store != "" && out.Store == in.Store &&
				(in.Role == "read" || in.Role == "watch")
		} else {
			same = (out.Role == "publish" || out.Role == "request") && in.Role == "subscribe" &&
				(in.Medium == "nats" || in.Medium == "jetstream")
		}
		if same && natsPatternCovers(in.Name, out.Name) {
			return in, true
		}
	}
	return via{}, false
}

func natsPatternCovers(filter, send string) bool {
	want, sent := strings.Split(filter, "."), strings.Split(send, ".")
	for _, tokens := range [][]string{want, sent} {
		for i, token := range tokens {
			if token == "" || strings.ContainsAny(token, " \t\r\n") ||
				(token != "*" && token != ">" && strings.ContainsAny(token, "*>")) ||
				(token == ">" && i != len(tokens)-1) {
				return false
			}
		}
	}
	for i, token := range want {
		if i >= len(sent) {
			return false
		}
		switch token {
		case ">":
			return true
		case "*":
			if sent[i] == ">" {
				return false
			}
		default:
			if sent[i] != token {
				return false
			}
		}
	}
	return len(want) == len(sent)
}

func describeNATSCallerEvidence(rows []row) {
	for i := range rows {
		r := &rows[i]
		if r.Kind != "nats" || len(r.From) == 0 || !natsSharedBusFile(r.From[0].File) {
			continue
		}
		at := r.From[0]
		receiver, open := r.To.(openEnd)
		if !open || at.callerFields == nil || slices.ContainsFunc(at.Callers, func(c caller) bool {
			return !natsSharedBusFile(c.File)
		}) {
			continue
		}
		r.To = openEnd{receiver.Reason + ". No direct caller outside the shared bus was recorded"}
	}
}

func natsSharedBusFile(file string) bool {
	return strings.HasPrefix(file, "packages/envoy/internal/bus/") ||
		strings.HasPrefix(file, "packages/envoy/envoybus/")
}
