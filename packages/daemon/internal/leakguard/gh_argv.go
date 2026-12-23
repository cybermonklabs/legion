package leakguard

import (
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
)

type ghArgv struct {
	endpoint     ghEndpoint
	fieldsAsBody bool
	records      []Record
	sent         GhSent
	upload       string
}

type ghEndpoint struct {
	kind ghEndpointKind
	text string
}

type ghEndpointKind int

const (
	ghEndpointREST ghEndpointKind = iota
	ghEndpointGraphQL
	ghEndpointStoredAsSent
)

func readGhArgv(args []string) ghArgv {
	argv := ghArgv{records: make([]Record, 0, len(args))}
	leaf, start := ghLeafOf(args)
	if leaf == nil {
		argv.readOther(args)
		return argv
	}
	for i := range start {
		argv.argument(args, i)
	}
	argv.readLeaf(args, leaf, start)
	return argv
}

type ghLeaf struct {
	path                      []string
	long                      map[string]bool
	short                     string
	endpoint                  bool
	bodyOption                string
	stdinBodyOption           string
	methodOption, methodShort string
}

var (
	ghAPILeaf = ghLeaf{
		path: []string{"api"}, long: ghAPIValueOptions, short: ghAPIShortValueOptions,
		endpoint: true, bodyOption: inputOption, methodOption: "--method", methodShort: "-X",
	}
	ghWorkflowRunLeaf = ghLeaf{
		path: []string{"workflow", "run"}, long: ghWorkflowRunValueOptions, short: ghWorkflowRunShortValueOptions,
		stdinBodyOption: jsonInputsOption,
	}
	ghLeaves = []*ghLeaf{&ghAPILeaf, &ghWorkflowRunLeaf}
)

var ghAPIValueOptions = map[string]bool{
	"--cache":     true,
	"--field":     true,
	"--header":    true,
	"--hostname":  true,
	"--input":     true,
	"--jq":        true,
	"--method":    true,
	"--preview":   true,
	"--raw-field": true,
	"--template":  true,
}

const ghAPIShortValueOptions = "FHXfpqt"

var ghWorkflowRunValueOptions = map[string]bool{
	"--field":     true,
	"--raw-field": true,
	"--ref":       true,
	"--repo":      true,
}

const ghWorkflowRunShortValueOptions = "FRfr"

var ghFieldOptions = map[string]bool{
	"-f":          false,
	"--raw-field": false,
	"-F":          true,
	"--field":     true,
}

func ghLeafOf(args []string) (*ghLeaf, int) {
	var words []string
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--":
			return nil, 0
		case arg == "-R" || arg == "--repo":
			i++
		case len(arg) > 1 && arg[0] == '-':
		default:
			words = append(words, arg)
			further := false
			for _, leaf := range ghLeaves {
				if len(leaf.path) < len(words) || !slices.Equal(leaf.path[:len(words)], words) {
					continue
				}
				if len(leaf.path) == len(words) {
					return leaf, i + 1
				}
				further = true
			}
			if !further {
				return nil, 0
			}
		}
	}
	return nil, 0
}

func (argv *ghArgv) readLeaf(args []string, leaf *ghLeaf, start int) {
	endpointNext, queries := leaf.endpoint, []int(nil)
	var stdinBody, fields, body bool
	var method string
read:
	for i := start; i < len(args); i++ {
		arg := args[i]
		var option, value string
		var attached bool
		switch {
		case arg == "--":
			for at := i; at < len(args); at++ {
				argv.argument(args, at)
				if endpointNext && at > i {
					endpointNext = false
					argv.readEndpoint(args, at)
				}
			}
			break read
		case strings.HasPrefix(arg, "--"):
			option, value, attached = strings.Cut(arg, "=")
			if !attached && !leaf.long[option] {
				argv.argument(args, i)
				if option == leaf.stdinBodyOption {
					stdinBody = true
				}
				continue
			}
		case len(arg) > 1 && arg[0] == '-':
			letter := 1 + strings.IndexAny(arg[1:], leaf.short)
			if letter == 0 {
				argv.argument(args, i)
				continue
			}
			option, value, attached = "-"+arg[letter:letter+1], strings.TrimPrefix(arg[letter+1:], "="), letter+1 < len(arg)
		default:
			argv.argument(args, i)
			if endpointNext {
				endpointNext = false
				argv.readEndpoint(args, i)
			}
			continue
		}
		at := i
		if !attached {
			argv.argument(args, i)
			if i+1 == len(args) {
				break
			}
			i++
			at, value = i, args[i]
		}
		if typed, field := ghFieldOptions[option]; field {
			fields = true
			if query := argv.field(args, at, option, value, typed); query >= 0 {
				queries = append(queries, query)
			}
			continue
		}
		argv.argument(args, at)
		switch option {
		case leaf.bodyOption:
			argv.sent.Names(option, value, "", StdinRequestBody)
			body = value != ""
		case leaf.stdinBodyOption:
			if on, err := strconv.ParseBool(value); err == nil {
				stdinBody = on
			}
		case leaf.methodOption, leaf.methodShort:
			method = value
		}
	}
	if stdinBody {
		argv.sent.UsesStdin(StdinRequestBody)
	}
	argv.fieldsAsBody = fields && !body && !strings.EqualFold(method, "GET")
	if argv.endpoint.kind == ghEndpointGraphQL {
		argv.records = spliceQueries(argv.records, queries)
	}
}

func (argv *ghArgv) readEndpoint(args []string, i int) {
	kind, decodedPath, query := ghAPIEndpoint(args[i])
	argv.endpoint = ghEndpoint{kind: kind, text: args[i]}
	if decodedPath != "" {
		argv.records = append(argv.records, Record{Label: argumentLabel(i) + ", path", Text: decodedPath})
	}
	argv.records = decodedQuery(argv.records, i, query)
}

func ghAPIEndpoint(endpoint string) (kind ghEndpointKind, decodedPath, query string) {
	escaped := endpoint
	if strings.Contains(endpoint, "://") {
		whole, err := url.Parse(endpoint)
		if err != nil {
			return ghEndpointStoredAsSent, "", ""
		}
		if !strings.EqualFold(whole.Hostname(), "api.github.com") {
			kind = ghEndpointStoredAsSent
		}
		escaped, query = whole.RawPath, whole.RawQuery
		if escaped == "" {
			escaped = whole.EscapedPath()
		}
	} else {
		escaped, _, _ = strings.Cut(escaped, "#")
		escaped, query, _ = strings.Cut(escaped, "?")
	}
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return kind, "", query
	}
	if kind == ghEndpointREST && strings.EqualFold(strings.Trim(path.Clean("/"+decoded), "/"), "graphql") {
		kind = ghEndpointGraphQL
	}
	if decoded == escaped {
		decoded = ""
	}
	return kind, decoded, query
}

func decodedQuery(records []Record, i int, query string) []Record {
	for pair := range strings.SplitSeq(query, "&") {
		rawKey, raw, _ := strings.Cut(pair, "=")
		key, keyErr := url.QueryUnescape(rawKey)
		value, err := url.QueryUnescape(raw)
		if keyErr != nil || err != nil || (key == rawKey && value == raw) {
			continue
		}
		label := argumentLabel(i) + ", query " + key
		if key != rawKey {
			records = append(records, Record{Label: label + " (name)", Text: key})
		}
		if value != raw {
			records = append(records, Record{Label: label, Text: value})
		}
	}
	return records
}

func spliceQueries(records []Record, queries []int) []Record {
	if len(queries) == 0 {
		return records
	}
	spliced := make([]Record, 0, len(records))
	for k, record := range records {
		if len(queries) > 0 && queries[0] == k {
			queries = queries[1:]
			spliced = append(spliced, queryRecords(record)...)
			continue
		}
		spliced = append(spliced, record)
	}
	return spliced
}

func (argv *ghArgv) field(args []string, at int, option, value string, typed bool) int {
	name, text, found := strings.Cut(value, "=")
	if !found {
		argv.argument(args, at)
		return -1
	}
	label := "the gh call's field " + name
	argv.records = append(argv.records, Record{Label: label + " (name)", Text: name})
	valueAt := len(argv.records)
	argv.records = append(argv.records, Record{Label: label, Text: text})
	if path, fromFile := strings.CutPrefix(text, "@"); typed && fromFile {
		argv.sent.Names(option, path, name, StdinField)
		return -1
	}
	if name != graphQLQuery {
		return -1
	}
	return valueAt
}

func (argv *ghArgv) readOther(args []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			for ; i < len(args); i++ {
				argv.argument(args, i)
			}
			return
		}
		argv.argument(args, i)
		name, after, found := strings.Cut(arg, "=")
		if ghUnreadUploads[name] && argv.upload == "" {
			argv.upload = name
		}
		var option, value string
		var attached bool
		switch {
		case strings.HasPrefix(arg, "-F"):
			option, value, attached = "-F", strings.TrimPrefix(arg[2:], "="), len(arg) > 2
		case ghFileOptions[name]:
			option, value, attached = name, after, found
		default:
			continue
		}
		if !attached {
			if i+1 == len(args) {
				break
			}
			i++
			argv.argument(args, i)
			value = args[i]
		}
		argv.sent.Names(option, value, "", StdinText)
	}
}

// GhSent is what a gh call's options name for gh to send to GitHub beside its argv: the files it
// sends as content, the use it makes of standard input, whether it sends that input at all, and
// the fields whose value it is. Its two methods are the one rule for what a value an option
// names is (Names, UsesStdin): a path a file named once, `-` standard input with the use its
// option makes of it, and two uses that differ no known use. Both readers of a gh call keep to
// it: this package's own, over a bare argv in the argv's order (readGhArgv), and
// internal/ghroute's, over its parse of the command by gh's help, in the order the options' names
// sort (its sentFiles). So the two name what one option's value sends the same way.
//
// Finding the values is each reader's own work — which options a call names, and the `<path>` of
// a field's `<name>=@<path>` — and the two read some calls apart: `gh pr create -dF <path>` is
// `--draft --body-file <path>` to internal/ghroute (TargetOf, sentFiles), which reads the leaf's
// help, and no file to this package's reader, which cannot tell it from `gh gist create`'s
// `--desc F` (readOther). What a call whose caller handed its parse sends is that parse's alone
// (GhRequest.Sent), so this package's reading decides it only where no caller parsed the call.
//
// The zero GhSent has named nothing, which is the parse of a call that sends nothing beside its
// argv.
type GhSent struct {
	API          *GhAPIRequest
	Files        []GhFile
	AttachedText []string
	stdinUse     StdinUse
	stdinNamed   bool
	stdinFields  []string
}

// GhAPIRequest holds a routed `gh api` request's endpoint and data options.
type GhAPIRequest struct {
	Endpoint    string
	Input       string
	Method      string
	Content     GhAPIContent
	RawFields   []string
	TypedFields []string
}

// GhAPIContent identifies which guarded REST request may contain base64 file data.
type GhAPIContent string

const (
	GhAPIContents GhAPIContent = "contents"
	GhAPIBlob     GhAPIContent = "blob"
)

func (api *GhAPIRequest) fields(yield func(string, bool) bool) {
	for _, field := range api.RawFields {
		if !yield(field, false) {
			return
		}
	}
	for _, field := range api.TypedFields {
		if !yield(field, true) {
			return
		}
	}
}

func (api *GhAPIRequest) fieldCount() int { return len(api.RawFields) + len(api.TypedFields) }

// Names reads path, the value of option where it names a file gh sends (field, the name of the
// field the file's text is the value of, "" for any other option): standard input, used as use
// says, where path is `-`; nothing where it is empty; and a file to send for any other path,
// which is named once, since a second record of one file is a second open and a second line of
// the same report.
//
// Standard input is no file to open: GhCall reads it as GhRequest.Sent says. What is kept is that
// it is named (StdinSent), the use the option makes of it (UsesStdin), and the field's name.
func (sent *GhSent) Names(option, path, field string, use StdinUse) {
	switch path {
	case "":
	case "-":
		if field != "" {
			sent.stdinFields = append(sent.stdinFields, field)
		}
		sent.UsesStdin(use)
	default:
		if !slices.ContainsFunc(sent.Files, func(file GhFile) bool { return file.Path == path }) {
			sent.Files = append(sent.Files, GhFile{Option: option, Path: path, Field: field})
		}
	}
}

// UsesStdin names standard input with use: for an option's `-` (Names), and on its own for an
// option that makes standard input an input with no path to name it by, `gh workflow run --json`,
// whose true makes it the run's inputs (StdinRequestBody). Two that name it with uses that differ
// leave its use StdinUnknown, in whichever order they come, since only one of them can have the
// input, and the guard then reads it both ways.
func (sent *GhSent) UsesStdin(use StdinUse) {
	switch {
	case !sent.stdinNamed:
		sent.stdinUse, sent.stdinNamed = use, true
	case sent.stdinUse != use:
		sent.stdinUse = StdinUnknown
	}
}

// StdinSent is whether any use of standard input is named (UsesStdin): whether the call sends its
// standard input to GitHub as content, which decides whether GhCall reads it (GhRequest.Sent).
func (sent *GhSent) StdinSent() bool {
	return sent.stdinNamed
}

func (argv *ghArgv) argument(args []string, i int) {
	argv.records = append(argv.records, Record{Label: argumentLabel(i), Text: args[i]})
}

func argumentLabel(i int) string {
	return "the gh call's argument " + strconv.Itoa(i)
}

// GhFile is one file a gh call would send as content: the option that named it, which a setup
// failure names; the path the argv wrote, which is the record's label; and, for a file a field
// names (`--field <name>=@<path>`, `-F <name>=@<path>`), the field's name, "" for every other
// option. The name is what says that a file is a GraphQL query, `query` in a `gh api graphql`
// call, which is read one literal at a time (graphQLRecords).
type GhFile struct {
	Option, Path, Field string
}

const inputOption = "--input"

const jsonInputsOption = "--json"

var ghFileOptions = map[string]bool{
	"--body-file":  true,
	"--notes-file": true,
	"--from-file":  true,
}

var ghUnreadUploads = map[string]bool{"--attach": true}
