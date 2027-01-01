package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var zzCatalogue goingapi.Catalogue

var groupRank = []string{"issues", "comments", "messages", "agents", "broadcasts", "asks", "artifacts", "projects",
	"priorities", "results", "me", "settings", "members", "deploys", "definitions"}

var lastNames = []string{"DELETE /api/v2/issues/{key}/subscribers/{session_id}", "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}"}

var fillerRecords = [][2]string{
	{"widget", "Polish"}, {"invoice", "Void"}, {"room booking", "Cancel"}, {"budget line", "Raise"}, {"vehicle", "Service"},
	{"recipe", "Publish"}, {"playlist", "Shuffle"}, {"warehouse bin", "Recount"}, {"shipment", "Reroute"}, {"coupon", "Expire"},
	{"payroll run", "Approve"}, {"seat plan", "Rearrange"}, {"menu item", "Price"}, {"parking permit", "Renew"},
	{"newsletter", "Schedule"}, {"camera feed", "Archive"}, {"loyalty card", "Top up"}, {"tour date", "Announce"},
	{"locker", "Assign"}, {"gift card", "Refund"}, {"bus route", "Reschedule"}, {"plant order", "Water"},
	{"timesheet", "Sign"}, {"conference badge", "Print"}, {"press release", "Embargo"}, {"vaccine slot", "Release"},
}

func rankOf(name string) (int, string) {
	if name == "text of a document" {
		return slices.Index(groupRank, "artifacts"), name
	}
	operation, held := zzCatalogue.Named(name)
	if !held {
		return len(groupRank) + 1, name
	}
	rank := slices.Index(groupRank, operation.Group)
	if rank < 0 {
		rank = len(groupRank)
	}
	fields := strings.Fields(name)
	if len(fields) < 2 {
		return rank, name
	}
	return rank, fields[1] + " " + fields[0] + " " + strings.Join(fields[2:], " ")
}

func deliberate(options map[string]string, seed string) ([]string, map[string]string) {
	place, _ := strconv.Atoi(strings.TrimPrefix(seed, "groups:"))
	var names []string
	for name := range options {
		if name != "none" && name != "text of a document" {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		ra, ka := rankOf(a)
		rb, kb := rankOf(b)
		if ra != rb {
			return ra - rb
		}
		return strings.Compare(ka, kb)
	})
	var middle []string
	for _, name := range []string{"none", "text of a document"} {
		if _, held := options[name]; held {
			middle = append(middle, name)
		}
	}
	at := min(max(place-1, 0), len(names))
	names = slices.Concat(names[:at], middle, names[at:])
	var last []string
	if os.Getenv("ZZ_LAST") != "" {
		for _, name := range lastNames {
			if _, held := options[name]; held {
				names = slices.DeleteFunc(names, func(other string) bool { return other == name })
				last = append(last, name)
			}
		}
	}
	if fill, _ := strconv.Atoi(os.Getenv("ZZ_FILL")); fill > len(names)+len(last) {
		options = maps2(options)
		for n := 0; len(names)+len(last) < fill; n++ {
			record := fillerRecords[n%len(fillerRecords)]
			name := fmt.Sprintf("POST /api/v2/%ss/{id}/f%02d", strings.ReplaceAll(record[0], " ", "-"), n)
			options[name] = fmt.Sprintf("%s a %s. %s a %s of the office's %s register, a bearer naming its session in actor. "+
				"For example: “%s the %s number %d”.", record[1], record[0], record[1], record[0], record[0], strings.ToLower(record[1]), record[0], 10+n)
			names = append(names, name)
		}
	}
	return append(names, last...), options
}

func maps2(options map[string]string) map[string]string {
	out := make(map[string]string, len(options))
	for name, said := range options {
		out[name] = said
	}
	return out
}

func hashed(name, salt string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(salt + name))
	return h.Sum64()
}

func hashOrder(options map[string]string, seed, id string) []string {
	place, _ := strconv.Atoi(strings.TrimPrefix(seed, "hash:"))
	salt := ""
	if strings.HasSuffix(id, "#2") {
		salt = "second "
	}
	var names []string
	for name := range options {
		if name != "none" {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(hashed(a, salt), hashed(b, salt)) })
	if _, held := options["none"]; held {
		names = slices.Insert(names, min(max(place-1, 0), len(names)), "none")
	}
	return names
}

func paired(questions map[string]agentloop.Question) (map[string]agentloop.Question, []string) {
	if os.Getenv("ZZ_PAIR") == "" {
		return questions, nil
	}
	out := map[string]agentloop.Question{}
	var ids []string
	for id, question := range questions {
		out[id] = question
		var options map[string]string
		if question.Type == "choice" && json.Unmarshal(question.Criteria, &options) == nil && len(options) >= 30 {
			out[id+"#2"] = question
			ids = append(ids, id)
		}
	}
	return out, ids
}

func averaged(found map[string]agentloop.Decision, ids []string) map[string]agentloop.Decision {
	for _, id := range ids {
		a, b := found[id], found[id+"#2"]
		delete(found, id+"#2")
		p := map[string]float64{}
		for name, v := range a.Probabilities {
			p[name] += v / 2
		}
		for name, v := range b.Probabilities {
			p[name] += v / 2
		}
		best := ""
		for _, name := range slices.Sorted(maps.Keys(p)) {
			if best == "" || p[name] > p[best] {
				best = name
			}
		}
		found[id] = agentloop.Decision{Type: "choice", Choice: best, Confidence: p[best], Probabilities: p}
	}
	return found
}
