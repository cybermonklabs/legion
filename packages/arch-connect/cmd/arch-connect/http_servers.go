package main

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

func httpServerOf(r row, u clientURL) string {
	v := r.Via[0]
	switch {
	case v.Medium == "github":
		return "GitHub (" + v.Store + ")"
	case u.host != "":
		return "the host " + u.host
	case len(u.base) > 0:
		return "the server the base URL " + holeText(u.base) + " names, known only at run time"
	}
	if ends, ok := r.To.([]end); ok {
		var names []string
		for _, e := range ends {
			names = append(names, e.Symbol)
		}
		return "the Go route served by " + strings.Join(names, ", ")
	}
	return "a server the code does not name"
}

func httpMergeServers(r row, servers []string, other row, server string) (row, []string) {
	for _, v := range r.Via {
		if v.Medium == other.Via[0].Medium && v.Store == other.Via[0].Store {
			return r, servers
		}
	}
	r.Via = append(r.Via, other.Via...)
	servers = append(servers, server)
	r.To = openEnd{fmt.Sprintf("the URL names one of %d servers, by a branch known only at run time: %s", len(servers), strings.Join(servers, "; or "))}
	return r, servers
}

func httpSubtreeServer(c candidate) bool {
	if c.r.value == nil || c.r.path != "/debug/pprof/" {
		return false
	}
	fn, ok := peel(c.r.value).(*ssa.Function)
	return ok && fn.String() == "net/http/pprof.Index"
}

func httpSubtreeNote(best []candidate) string {
	if slices.ContainsFunc(best, httpSubtreeServer) {
		return "; net/http/pprof.Index serves every profile below /debug/pprof/ by its name"
	}
	return ""
}

func httpServedFirst(best []candidate) (served, unserved []candidate) {
	for _, c := range best {
		if len(c.r.stores) > 0 {
			served = append(served, c)
		} else {
			unserved = append(unserved, c)
		}
	}
	if len(served) == 0 || len(unserved) == 0 {
		return best, nil
	}
	return served, unserved
}

func httpUnservedNote(unserved []candidate) string {
	if len(unserved) == 0 {
		return ""
	}
	return fmt.Sprintf("; %d routes that no main package serves also match, and do not compete with a route a program serves: %s", len(unserved), candidateList(unserved))
}
