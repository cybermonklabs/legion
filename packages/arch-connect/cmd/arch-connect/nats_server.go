package main

import (
	"fmt"
	"strings"
)

type natsThingEnd struct {
	Thing string `json:"thing"`
}

var natsServerStreamPrefixes = []string{
	"$JS.API.STREAM.CREATE.", "$JS.API.STREAM.UPDATE.", "$JS.API.STREAM.DELETE.", "$JS.API.STREAM.INFO.",
	"$JS.API.STREAM.PURGE.", "$JS.API.STREAM.SNAPSHOT.", "$JS.API.STREAM.RESTORE.", "$JS.API.STREAM.MSG.GET.",
	"$JS.API.STREAM.MSG.DELETE.", "$JS.API.STREAM.LEADER.STEPDOWN.", "$JS.API.STREAM.PEER.REMOVE.",
	"$JS.API.CONSUMER.CREATE.", "$JS.API.CONSUMER.DURABLE.CREATE.", "$JS.API.CONSUMER.INFO.",
	"$JS.API.CONSUMER.DELETE.", "$JS.API.CONSUMER.NAMES.", "$JS.API.CONSUMER.LIST.", "$JS.API.CONSUMER.MSG.NEXT.",
	"$JS.API.CONSUMER.LEADER.STEPDOWN.", "$JS.API.CONSUMER.PAUSE.", "$JS.API.DIRECT.GET.",
}

func natsServerSubject(name string) (stream string, api, advisory bool) {
	switch {
	case strings.HasPrefix(name, "$JS.API."):
		api = true
		for _, prefix := range natsServerStreamPrefixes {
			if rest, ok := strings.CutPrefix(name, prefix); ok {
				stream, _, _ = strings.Cut(rest, ".")
				break
			}
		}
	case strings.HasPrefix(name, "$JS.EVENT.ADVISORY."):
		advisory = true
		tokens := strings.Split(name, ".")
		if len(tokens) > 5 && (tokens[3] == "STREAM" || tokens[3] == "CONSUMER") && !natsWildcardToken(tokens[4]) {
			stream = tokens[5]
		}
	}
	if stream == "" || natsWildcardToken(stream) || strings.ContainsAny(stream, "| ") {
		stream = ""
	}
	return stream, api, advisory
}

func natsWildcardToken(token string) bool { return token == "*" || token == ">" }

type natsHeaderCite struct{ stream, at string }

func natsServerOnly(subject string) (string, bool) {
	switch subject {
	case "$SYS.REQ.USER.AUTH":
		return "it is the auth callout's request subject, which the server sends to the callout service for each connection it authorizes when its authorization block holds auth_callout (the configuration that turns the callout on is in no module the generator loads)", true
	case "$JS.EVENT.ADVISORY.API":
		return "it is the JetStream API audit advisory, which the server sends for each JetStream API call", true
	}
	return "", false
}

func natsServerEnds(rows []row, headers map[int]natsHeaderCite) {
	for i := range rows {
		r := &rows[i]
		if r.Kind != "nats" || len(r.Via) == 0 {
			continue
		}
		if h, ok := headers[i]; ok && natsStoredEnd(r, h) {
			continue
		}
		if natsServerSubscription(r) {
			continue
		}
		if _, joined := r.To.([]end); joined && r.Via[0].Role != "subscribe" {
			continue
		}
		streams := map[string]bool{}
		allAPI, allAdvisory, unnamed := true, true, false
		for _, v := range r.Via {
			if v.Name == "" || v.Open != "" {
				unnamed = true
				break
			}
			stream, api, advisory := natsServerSubject(v.Name)
			producer := v.Role == "publish" || v.Role == "request"
			allAPI = allAPI && api && producer
			allAdvisory = allAdvisory && advisory && v.Role == "subscribe"
			streams[stream] = true
		}
		if unnamed || !allAPI && !allAdvisory {
			continue
		}
		if len(streams) == 1 && !streams[""] {
			var stream string
			for s := range streams {
				stream = s
			}
			what := "answers it"
			if allAdvisory {
				what = "sends it"
			}
			r.Join.Detail += fmt.Sprintf("; the JetStream server %s for stream %s", what, stream)
			if allAdvisory {
				natsThingReads(r, natsThingEnd{"nats|stream:" + stream}, "the JetStream server sends this advisory for stream "+stream)
				continue
			}
			r.To = natsThingEnd{"nats|stream:" + stream}
			continue
		}
		if allAPI {
			r.To = openEnd{"the JetStream server answers this API subject, and the subject names no one stream"}
		}
	}
}

func natsStoredEnd(r *row, h natsHeaderCite) bool {
	if _, open := r.To.(openEnd); !open {
		return false
	}
	sent := false
	for _, v := range r.Via {
		if v.Medium != "jetstream" || v.Role != "publish" || v.Store != h.stream {
			return false
		}
		sent = sent || !natsRefused(v)
	}
	if !sent {
		return false
	}
	for j := range r.Via {
		if !natsRefused(r.Via[j]) {
			r.Via[j].How += fmt.Sprintf("; the Nats-Expected-Stream header set at %s names stream %s, so that stream stores the message or the server refuses it", h.at, h.stream)
		}
	}
	r.To = natsThingEnd{"nats|stream:" + h.stream}
	r.Join.Detail += fmt.Sprintf("; stream %s stores it (its Nats-Expected-Stream header, %s), and no reader in the rows joins it", h.stream, h.at)
	return true
}

func natsServerSubscription(r *row) bool {
	rules := make([]string, len(r.Via))
	for j, v := range r.Via {
		rule, ok := natsServerOnly(v.Name)
		if !ok || v.Role != "subscribe" || v.Open != "" {
			return false
		}
		rules[j] = rule
	}
	for j := range r.Via {
		r.Via[j].How += "; only the NATS server sends this subject: " + rules[j]
	}
	r.Join.Detail += "; the NATS server sends it"
	natsThingReads(r, natsThingEnd{"nats"}, "only the NATS server sends this subject")
	return true
}

func natsThingReads(r *row, thing natsThingEnd, what string) {
	readers, ok := r.To.([]end)
	if !ok || len(readers) == 0 {
		why := "the code that reads the subscription's messages is not resolved"
		if open, isOpen := r.To.(openEnd); isOpen && open.Reason != "" {
			why += ": " + open.Reason
		}
		r.To = openEnd{what + ", and " + why}
		return
	}
	sub := r.From[0]
	r.Join.Detail += fmt.Sprintf("; the subscription is made at %s:%d:%d (%s), and its messages are read at the row's from ends", sub.File, sub.Line, sub.Col, sub.Expr)
	r.From = readers
	r.To = thing
}
