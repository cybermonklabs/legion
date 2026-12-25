package topology

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/topology"
)

// CapturePublishers is a subject a family table captures and its effective publishers among the
// static users of auth.conf: each as a row's Writers name a static user, static:<name>, or as
// nkey:<public nkey> where auth.conf gives the user no name.
type CapturePublishers struct {
	Capture    string
	Publishers []string
}

// StaticUserCensus reads the static users of one stack's rendered auth.conf, the users of its
// authorization block and of each account, and judges each row of families whose capture overlaps
// a subject of captured, the subjects the stack's streams capture, compared as NATS subject
// wildcards as the deny read matches a capture with a family, so a wider capture such as
// notifications.envoy.> judges a notifications.envoy.mailbox.> row. It returns the judged rows
// alone, in the order of families, each with each static user that can publish on the row's
// capture. A user can publish on a subject where its publish allow minus deny reaches it, or where
// that allow minus deny reaches the local subject of an import that carries the publish onto it: a
// service import of the user's account, onto its subject in the exporting account and onto each
// subject the exporting account's mappings map that subject to; a stream import another account
// takes from the user's account, onto its local subject there; and every chain of those. A mapping
// of the user's own account adds nothing, since nats-server checks the allow against the subject
// the mapping gives. A token that holds a placeholder ($1 or {{...}}) widens its subject to every
// subject from that token on.
//
// Its error names each such user of a judged row that the row's Writers do not name, and a user
// whose name auth.conf does not give is named by no row; with that error it still returns the whole
// census. Where captured overlaps no row's capture it returns an empty census and no error. It
// refuses an empty families, an empty captured, an auth.conf it cannot read and an import of
// neither one service nor one stream. The deny read of `envoy-infra topology` judges the static
// users of the hub by the same rule.
func StaticUserCensus(authConf string, families []Family, captured []string) ([]CapturePublishers, error) {
	switch {
	case len(families) == 0:
		return nil, errors.New("the family table is empty, so the census judges no capture's writers")
	case len(captured) == 0:
		return nil, errors.New("no subject is captured, so the census judges no capture's writers")
	}
	users, err := staticUsersOf(authConf)
	if err != nil {
		return nil, fmt.Errorf("read the static users of auth.conf: %w", err)
	}
	census := make([]CapturePublishers, 0, len(families))
	var refusals []error
	for _, row := range families {
		if !slices.ContainsFunc(captured, func(subject string) bool { return topology.SubjectsOverlap(subject, row.Capture) }) {
			continue
		}
		publishers, refused := row.staticCensus(users, row.Capture)
		census = append(census, CapturePublishers{Capture: row.Capture, Publishers: publishers})
		for _, reason := range refused {
			refusals = append(refusals, errors.New(reason))
		}
	}
	return census, errors.Join(refusals...)
}

func (row Family) staticCensus(users []staticUser, subject string) (publishers, refusals []string) {
	for _, user := range users {
		if !user.publishesOn(subject) {
			continue
		}
		publishers = append(publishers, user.identity())
		if user.name == "" || !slices.Contains(row.Writers, user.identity()) {
			refusals = append(refusals, fmt.Sprintf("%s, no writer of %s, can publish on it", user, row.Capture))
		}
	}
	return publishers, refusals
}

type staticUser struct {
	name, nkey  string
	allow, deny []string
	carried     []string
}

func (u staticUser) identity() string {
	if u.name == "" {
		return "nkey:" + u.nkey
	}
	return "static:" + u.name
}

func (u staticUser) String() string {
	if u.name == "" {
		return "the static user of nkey " + u.nkey + ", whose name auth.conf does not give"
	}
	return "the static user " + u.name
}

func (u staticUser) publishesOn(subject string) bool {
	return reaches(u.allow, u.deny, subject) ||
		slices.ContainsFunc(u.carried, func(carried string) bool { return topology.SubjectsOverlap(carried, subject) })
}

var userLine = regexp.MustCompile(`^\s*\{.*"nkey":\s*"([A-Z0-9]+)"`)

const globalAccount = "$G"

// nats-server keeps no name for an nkey user, so a user's name is the comment line the render
// writes above its entry.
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
	accounts, _ := field(parsed, "accounts").(map[string]any)
	paths, err := importPathsOf(accounts)
	if err != nil {
		return nil, err
	}
	var users []staticUser
	collect := func(block map[string]any, account, where string) error {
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
			user.carried = carriedOf(user, account, paths)
			users = append(users, user)
		}
		return nil
	}
	if block, ok := field(parsed, "authorization").(map[string]any); ok {
		if err := collect(block, globalAccount, "authorization"); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		if block, ok := accounts[name].(map[string]any); ok {
			if err := collect(block, name, "accounts."+name); err != nil {
				return nil, err
			}
		}
	}
	return users, nil
}

type importPath struct{ from, on, into, onto string }

func importPathsOf(accounts map[string]any) ([]importPath, error) {
	var paths []importPath
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		block, _ := accounts[name].(map[string]any)
		entries, _ := field(block, "imports").([]any)
		for i, entry := range entries {
			fields, _ := entry.(map[string]any)
			service, isService := field(fields, "service").(map[string]any)
			stream, isStream := field(fields, "stream").(map[string]any)
			source := service
			if isStream {
				source = stream
			}
			exporter, _ := field(source, "account").(string)
			subject, _ := field(source, "subject").(string)
			if isService == isStream || exporter == "" || subject == "" {
				return nil, fmt.Errorf("accounts.%s imports[%d] is no import of one service or one stream that names its account and subject", name, i)
			}
			to, _ := field(fields, "to").(string)
			if isStream {
				onto := cmp.Or(to, subject)
				if prefix, _ := field(fields, "prefix").(string); prefix != "" {
					onto = strings.TrimSuffix(prefix, ".") + "." + subject
				}
				paths = append(paths, importPath{from: exporter, on: widened(subject), into: name, onto: widened(onto)})
				continue
			}
			landings, err := mappedFrom(accounts[exporter], subject)
			if err != nil {
				return nil, fmt.Errorf("accounts.%s mappings %w", exporter, err)
			}
			for _, onto := range landings {
				paths = append(paths, importPath{from: name, on: widened(cmp.Or(to, subject)), into: exporter, onto: widened(onto)})
			}
		}
	}
	return paths, nil
}

func mappedFrom(account any, subject string) ([]string, error) {
	block, _ := account.(map[string]any)
	mappings, _ := field(block, "mappings", "maps").(map[string]any)
	landings := []string{subject}
	for _, source := range slices.Sorted(maps.Keys(mappings)) {
		if !topology.SubjectsOverlap(source, subject) {
			continue
		}
		destinations, err := destinationsOf(mappings[source])
		if err != nil {
			return nil, fmt.Errorf("%s %w", source, err)
		}
		landings = append(landings, destinations...)
	}
	return landings, nil
}

func destinationsOf(raw any) ([]string, error) {
	switch value := raw.(type) {
	case string:
		return []string{value}, nil
	case map[string]any:
		if destination, ok := field(value, "dest", "destination").(string); ok {
			return []string{destination}, nil
		}
	case []any:
		var destinations []string
		for _, each := range value {
			more, err := destinationsOf(each)
			if err != nil {
				return nil, err
			}
			destinations = append(destinations, more...)
		}
		return destinations, nil
	}
	return nil, fmt.Errorf("maps to %v, which is no destination", raw)
}

var placeholder = regexp.MustCompile(`^\$\d+$|\{\{`)

func widened(subject string) string {
	tokens := strings.Split(subject, ".")
	for i, token := range tokens {
		if placeholder.MatchString(token) {
			return strings.Join(append(tokens[:i:i], ">"), ".")
		}
	}
	return subject
}

func carriedOf(user staticUser, account string, paths []importPath) []string {
	type landing struct{ account, subject string }
	var queue []landing
	for _, path := range paths {
		if path.from == account && reaches(user.allow, user.deny, path.on) {
			queue = append(queue, landing{path.into, path.onto})
		}
	}
	if len(queue) == 0 {
		return nil
	}
	seen := map[landing]bool{}
	var carried []string
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if seen[next] {
			continue
		}
		seen[next] = true
		carried = append(carried, next.subject)
		for _, path := range paths {
			if path.from == next.account && topology.SubjectsOverlap(path.on, next.subject) {
				queue = append(queue, landing{path.into, path.onto})
			}
		}
	}
	return carried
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
