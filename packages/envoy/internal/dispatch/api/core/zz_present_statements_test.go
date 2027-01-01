//go:build testhooks

package core

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

var zzPointer = regexp.MustCompile(`0x[0-9a-f]+`)

func TestZZPresentStatements(t *testing.T) {
	out := map[string]string{}
	put := func(name string, item meaningItemStatement) {
		out[name] = fmt.Sprintf("%d %v\n%s", item.first, item.unread, item.sql)
	}
	try := func(name string, build func() meaningItemStatement) {
		defer func() {
			if r := recover(); r != nil {
				out[name] = fmt.Sprintf("panics: %v", r)
			}
		}()
		put(name, build())
	}
	arms := map[string]*meaningVectorArmKind{}
	for _, list := range [][]*meaningVectorArmKind{meaningVectorArmKinds, searchMeaningVectorArms, meaningVectorFormArms} {
		for _, arm := range list {
			arms[arm.name+"/"+arm.graph.Key] = arm
		}
	}
	scopes := []searchProjectScope{searchOneProject, searchSeveralProjects}
	for name, arm := range arms {
		for kind := meaningItemKind(0); kind <= meaningCandidatesItem; kind++ {
			for _, window := range []searchWindow{searchSince, searchUntil} {
				for _, scope := range scopes {
					try(fmt.Sprintf("item %s %d %d %d", name, kind, window, scope), func() meaningItemStatement { return meaningItemSQL(arm, kind, window, scope) })
				}
			}
		}
		for _, kind := range []meaningItemKind{meaningPassItem, meaningCodeItem, meaningKeptItem} {
			for _, window := range []searchWindow{searchSince, searchUntil} {
				for _, scope := range scopes {
					for filters := meaningFilters(0); filters < 16; filters++ {
						try(fmt.Sprintf("filtered %s %d %d %d %d", name, kind, window, scope, filters), func() meaningItemStatement {
							return meaningFilteredSQL(arm, kind, window, scope, filters)
						})
					}
				}
			}
		}
		out["rows "+name] = meaningVectorRowsSQL(arm)
	}
	until := time.Unix(0, 0)
	for kinds := SearchKinds(0); kinds < 64; kinds++ {
		for _, project := range []string{"", "ONE"} {
			for _, before := range []*time.Time{nil, &until} {
				parameters := SearchParameters{Text: "words", Project: project, Kinds: kinds, Until: before, Limit: 10}
				name := fmt.Sprintf("pages %d %q %t", kinds, project, before != nil)
				func() {
					defer func() {
						if r := recover(); r != nil {
							out[name] = fmt.Sprintf("panics: %v", r)
						}
					}()
					out[name] = zzPointer.ReplaceAllString(fmt.Sprintf("%+v", *parameters.pageStatements()), "pointer")
				}()
			}
		}
	}
	names := make([]string, 0, len(out))
	for name := range out {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	panics := 0
	for _, name := range names {
		if strings.HasPrefix(out[name], "panics") {
			panics++
		}
		fmt.Fprintf(&b, "%x %s %d\n", sha256.Sum256([]byte(out[name])), name, len(out[name]))
	}
	groups := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		group := strings.Fields(line)[1]
		groups[group] = append(groups[group], line)
	}
	for _, group := range []string{"item", "filtered", "rows", "pages"} {
		t.Logf("ZZ %s %d %x", group, len(groups[group]), sha256.Sum256([]byte(strings.Join(groups[group], "\n"))))
	}
	for _, line := range append(groups["rows"], groups["pages"]...) {
		t.Log("ZZLINE " + line)
	}
	t.Logf("%d texts, %d panics", len(names), panics)
}
