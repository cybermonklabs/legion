package topology

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"
)

type staticUser struct {
	name, nkey  string
	allow, deny []string
}

func (u staticUser) identity() string {
	if u.name == "" {
		return ""
	}
	return "static:" + u.name
}

func (u staticUser) String() string {
	if u.name == "" {
		return "the static user of nkey " + u.nkey + ", whose name auth.conf does not give"
	}
	return "the static user " + u.name
}

var userLine = regexp.MustCompile(`^\s*\{.*"nkey":\s*"([A-Z0-9]+)"`)

// staticUsersOf reads the static users of an auth.conf as nats-server reads it, each user of the
// authorization block and of each account with its publish allow and deny. nats-server keeps no
// name for an nkey user, so a user's name is the comment line the render writes above its entry.
func staticUsersOf(text string) ([]staticUser, error) {
	parsed, err := conf.Parse(text)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	lines := strings.Split(text, "\n")
	for i := 1; i < len(lines); i++ {
		comment, isComment := strings.CutPrefix(strings.TrimSpace(lines[i-1]), "#")
		match := userLine.FindStringSubmatch(lines[i])
		if fields := strings.Fields(comment); isComment && match != nil && len(fields) == 1 {
			names[match[1]] = fields[0]
		}
	}
	var users []staticUser
	collect := func(block map[string]any, where string) error {
		defaults, err := permissionsOf(field(block, "default_permissions"))
		if err != nil {
			return fmt.Errorf("%s default_permissions: %w", where, err)
		}
		entries, _ := field(block, "users").([]any)
		for i, entry := range entries {
			fields, ok := entry.(map[string]any)
			if !ok {
				return fmt.Errorf("%s users[%d] is no object", where, i)
			}
			user := staticUser{allow: defaults.allow, deny: defaults.deny}
			user.nkey, _ = field(fields, "nkey").(string)
			user.name, _ = field(fields, "user").(string)
			if user.name == "" {
				user.name = names[user.nkey]
			}
			if raw := field(fields, "permissions"); raw != nil {
				own, err := permissionsOf(raw)
				if err != nil {
					return fmt.Errorf("%s users[%d] permissions: %w", where, i, err)
				}
				user.allow, user.deny = own.allow, own.deny
			}
			users = append(users, user)
		}
		return nil
	}
	if block, ok := field(parsed, "authorization").(map[string]any); ok {
		if err := collect(block, "authorization"); err != nil {
			return nil, err
		}
	}
	accounts, _ := field(parsed, "accounts").(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		if block, ok := accounts[name].(map[string]any); ok {
			if err := collect(block, "accounts."+name); err != nil {
				return nil, err
			}
		}
	}
	return users, nil
}

type publishRules struct{ allow, deny []string }

func permissionsOf(raw any) (publishRules, error) {
	if raw == nil {
		return publishRules{}, nil
	}
	block, ok := raw.(map[string]any)
	if !ok {
		return publishRules{}, errors.New("is no object")
	}
	publish := field(block, "publish", "pub", "import")
	if publish == nil {
		return publishRules{}, nil
	}
	if rules, ok := publish.(map[string]any); ok {
		allow, err := subjectsOf(field(rules, "allow"))
		if err != nil {
			return publishRules{}, fmt.Errorf("publish allow %w", err)
		}
		deny, err := subjectsOf(field(rules, "deny"))
		if err != nil {
			return publishRules{}, fmt.Errorf("publish deny %w", err)
		}
		return publishRules{allow: allow, deny: deny}, nil
	}
	allow, err := subjectsOf(publish)
	if err != nil {
		return publishRules{}, fmt.Errorf("publish %w", err)
	}
	return publishRules{allow: allow}, nil
}

func subjectsOf(raw any) ([]string, error) {
	switch value := raw.(type) {
	case nil:
		return nil, nil
	case string:
		return []string{value}, nil
	case []any:
		subjects := make([]string, 0, len(value))
		for _, each := range value {
			subject, ok := each.(string)
			if !ok {
				return nil, fmt.Errorf("holds %v, which is no subject", each)
			}
			subjects = append(subjects, subject)
		}
		return subjects, nil
	}
	return nil, fmt.Errorf("is %v, which is no subject or list of subjects", raw)
}

func field(block map[string]any, names ...string) any {
	for key, value := range block {
		if slices.Contains(names, strings.ToLower(key)) {
			return value
		}
	}
	return nil
}
