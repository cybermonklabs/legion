package cedarconvert

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

const target = "context.target"

func disjunction(terms []string) string {
	if len(terms) == 0 {
		return ""
	}
	return "(" + strings.Join(terms, " || ") + ")"
}

func guarded(field, term string) string { return "(" + target + " has " + field + " && " + term + ")" }

func repositories(patterns []string) string {
	terms := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.ToLower(pattern)
		if owner, any := strings.CutSuffix(pattern, "/*"); any {
			terms = append(terms, target+".repository in "+entity("GitHubAccount", owner))
		} else {
			terms = append(terms, target+".repository == "+entity("GitHubRepository", pattern))
		}
	}
	return guarded("repository", disjunction(terms))
}

func selectionTarget(s policy.Secret, rules, fallback proxyrules.Rules) (condition, permissions string, err error) {
	p := s.Profile
	if p.GitHub == nil || p.GitHub.Value == githubname.ValueApp {
		return "", "", nil
	}
	if len(p.GitHub.Accounts) == 0 || len(p.GitHub.Permissions) == 0 {
		return "", "", fmt.Errorf("selection needs accounts and permissions")
	}
	terms := make([]string, 0, 6)
	accounts := make([]string, 0, len(p.GitHub.Accounts))
	for _, account := range p.GitHub.Accounts {
		accounts = append(accounts, strings.ToLower(account)+"/*")
	}
	terms = append(terms, repositories(accounts))
	if len(p.GitHub.Repositories) != 0 {
		terms = append(terms, repositories(p.GitHub.Repositories))
	}
	var levels, annotation []string
	for _, permission := range slices.Sorted(maps.Keys(p.GitHub.Permissions)) {
		level := p.GitHub.Permissions[permission]
		annotation = append(annotation, permission+":"+level)
		for _, at := range []string{"read", "write", "admin"} {
			levels = append(levels, strconv.Quote(permission+":"+at))
			if at == level {
				break
			}
		}
	}
	rest := guarded("requestType", "["+strings.Join(levels, ", ")+"].containsAll("+target+".requestType)")
	graphql := guarded("graphqlType", `["query", "mutation"].contains(`+target+`.graphqlType)`)
	terms = append(terms, disjunction([]string{rest, graphql}))
	if s.Proxy != "" {
		kind := rules.Kind(s.Proxy)
		if kind == nil {
			kind = fallback.Kind(s.Proxy)
		}
		if kind == nil || len(kind.Hosts) == 0 {
			return "", "", fmt.Errorf("proxy kind %q has no hosts", s.Proxy)
		}
		terms = append(terms, hostsCondition(kind.Hosts))
		for _, allow := range [][]proxyrules.Allow{kind.Allow, p.Allow} {
			if cond := allowCondition(allow); cond != "" {
				terms = append(terms, cond)
			}
		}
	}
	return strings.Join(terms, " && "), strings.Join(annotation, ","), nil
}

func hostsCondition(hosts []string) string {
	var patterns, literals []string
	for _, host := range hosts {
		host = strings.ToLower(host)
		if strings.HasPrefix(host, "*.") {
			patterns = append(patterns, target+".host like "+strconv.Quote(host))
		} else {
			literals = append(literals, strconv.Quote(host))
		}
	}
	if len(literals) != 0 {
		patterns = append(patterns, "["+strings.Join(literals, ", ")+"].contains("+target+".host)")
	}
	return guarded("host", disjunction(patterns))
}

func allowCondition(allow []proxyrules.Allow) string {
	if allow == nil {
		return ""
	}
	if len(allow) == 0 {
		return "false"
	}
	terms := make([]string, 0, len(allow))
	for _, row := range allow {
		method := guarded("method", target+".method == "+strconv.Quote(row.Method))
		path := target + ".path"
		prefix := row.PathPrefix
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		// Cedar's '*' is special only in a like pattern, including where the allow prefix contains one literally.
		literal := strings.ReplaceAll(strconv.Quote(prefix), "*", `\*`)
		pattern := literal[:len(literal)-1] + `*"`
		pathCheck := guarded("path", "("+path+" == "+strconv.Quote(row.PathPrefix)+" || "+path+" like "+pattern+")")
		term := method + " && " + pathCheck
		if row.Host != "" {
			term += " && " + guarded("host", target+".host == "+strconv.Quote(strings.ToLower(row.Host)))
		}
		terms = append(terms, "("+term+")")
	}
	return disjunction(terms)
}
