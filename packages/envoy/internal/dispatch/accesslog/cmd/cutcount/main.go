// Command cutcount counts the request lines Dispatch served at a cut, for the count of the reads
// at a cut that picks the payload shadows whose entities get typed history. It holds the count's
// Cloud Logging filter over a window [-start, -end) (countFilter): the lines of Dispatch's
// container whose textPayload holds the request line's msg whole and matches the cut term, a cut
// field, as_of or token, after a space (cutTerm). -print-filter prints that filter, which the scan
// of view dispatch-requests sends as it is.
//
// It reads Cloud Logging's entries:list answers on its standard input, one JSON object per page,
// concatenated, as that scan writes them, and each entry's textPayload; with -lines it reads one
// line per line of its input instead. It prints the filter first, so a reader can quote it. It
// applies the filter's textPayload terms to each line, so it counts what the counting query finds
// and no other line; Cloud Logging applies the resource and timestamp terms before it answers. It
// reads each line the filter finds as a request line (accesslog.ParseCutRequestLine) and prints
// the exact count of those lines per method, route, cut and status (accesslog.CutCount): the
// qualifying rows, then apart from them the refused rows, whose status is 400 to 498
// (accesslog.Refusal). A line the filter finds can still carry no cut at its top level, where the
// cut term's text is inside a quoted field, such as a user agent; it is counted at no cut.
//
//	cutcount -start START -end END [-lines] [-shadows FILE]... < INPUT
//	cutcount -start START -end END -print-filter
//
// -cut replaces cutTerm in the filter, for a negative control that drops a value of cut from it.
//
// A -shadows file holds the lines TestAPastTimeStatementReadsNoShadowedTableDirectly logs, each
// shadowed table that a route's reads at a cut bound:
//
//	bound_shadows route="<METHOD> <pattern>" tables=<table>,<table>,...
//
// anywhere on a line, so that test's go test -v output serves as it is. A second file of the same
// form adds the tables that a reader of a route's SQL found on a branch the test's world did not
// reach. With the map, cutcount joins each counted method and route on it, a HEAD line on its
// route's GET entry, since the server's mux serves HEAD with the GET route's handler, and prints
// each counted route's tables and the pick of the twelve payload shadows' entities: each entity's
// qualifying count, a request counted once for each entity whose shadow its route binds, and
// whether it is picked, which it is when that count is at least 1. A refused line, and a shadow
// that is no entity's (an append-only table's, graph_tuples'), count toward no entity. A map line
// that names a table that is no shadowed table (asof.ShadowedTables), such as a misspelt one, is
// refused, so it cannot count toward no entity unseen.
//
// It exits 0 once it has counted every line, 1 when an entry holds a line it cannot read, which it
// names on standard error, when the map holds no entry for a route the count saw, whatever the
// route's status, which it names and then prints no pick, or when a map line names a table that is
// no shadowed table, which it names with the line before it reads its input, and 2 when its
// flags, its input or a map file cannot be read.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// payloadEntities are the twelve entities whose shadows read the events' payloads, which the count
// picks from. The other shadowed tables are the six append-only tables and graph_tuples.
var payloadEntities = [...]string{
	"issues", "issue_links", "issue_external_links", "issue_components", "projects", "asks",
	"ask_followers", "comments", "messages", "comment_deliveries", "message_deliveries", "artifacts",
}

// The terms of the count's Cloud Logging filter (countFilter). Cloud Logging reads =~ as RE2, as
// Go's regexp package does, so the cut term is one text for the query and for this command.
const (
	// resourceTerms select the entries of Dispatch's own container.
	resourceTerms = `resource.type="k8s_container" resource.labels.namespace_name="dispatch" resource.labels.container_name="envoy-dispatch"`
	// messageTerm is the text the filter's textPayload:"..." term holds: the request line's msg,
	// whole, since the previous-shared-token warning's message starts with the same words.
	messageTerm = `msg="` + accesslog.Message + `"`
	// cutTerm is the regexp of the filter's textPayload=~"..." term: a cut field, as_of or token,
	// after a space and before a space or the end of the line.
	cutTerm = ` cut=(as_of|token)( |$)`
)

// countFilter is the count's Cloud Logging filter over [start, end), each written as Cloud Logging
// takes a time, with cut the regexp of its cut term (cutTerm, but for a negative control).
func countFilter(cut, start, end string) string {
	return resourceTerms + " textPayload:" + strconv.Quote(messageTerm) + " textPayload=~" + strconv.Quote(cut) +
		" timestamp>=" + strconv.Quote(start) + " timestamp<" + strconv.Quote(end)
}

// boundShadowsMarker starts the part of a map file's line that names one route's shadows.
const boundShadowsMarker = "bound_shadows route="

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("cutcount", flag.ContinueOnError)
	flags.SetOutput(stderr)
	start := flags.String("start", "", "the start of the count's window, the filter's timestamp>=")
	end := flags.String("end", "", "the end of the count's window, the filter's timestamp<")
	cut := flags.String("cut", cutTerm, "the regexp of the filter's cut term, for a negative control that drops a value of cut")
	printFilter := flags.Bool("print-filter", false, "print the count's Cloud Logging filter and exit")
	plain := flags.Bool("lines", false, "read one line per line of the input, rather than entries:list answers")
	var shadowFiles []string
	flags.Func("shadows", "a file of bound_shadows lines to join each counted route on; give it again for each further file", func(path string) error {
		shadowFiles = append(shadowFiles, path)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *start == "" || *end == "" {
		_, _ = fmt.Fprintln(stderr, "usage: cutcount -start START -end END [-lines] [-shadows FILE]... < INPUT | cutcount -start START -end END -print-filter")
		return 2
	}
	cutPattern, err := regexp.Compile(*cut)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cutcount: -cut: %v\n", err)
		return 2
	}
	filter := countFilter(*cut, *start, *end)
	if *printFilter {
		_, _ = fmt.Fprintln(stdout, filter)
		return 0
	}
	var shadows map[string]map[string]bool
	if len(shadowFiles) > 0 {
		var strangers []string
		if shadows, strangers, err = readShadows(shadowFiles); err != nil {
			_, _ = fmt.Fprintf(stderr, "cutcount: %v\n", err)
			return 2
		}
		for _, stranger := range strangers {
			_, _ = fmt.Fprintf(stderr, "cutcount: %s\n", stranger)
		}
		if len(strangers) > 0 {
			return 1
		}
	}

	var count accesslog.CutCount
	read, found := 0, 0
	var unread []string
	add := func(source, text string) {
		read++
		if !strings.Contains(text, messageTerm) || !cutPattern.MatchString(text) {
			return
		}
		found++
		line, ok := accesslog.ParseCutRequestLine(text)
		if !ok {
			unread = append(unread, fmt.Sprintf("%s: %q", source, text))
			return
		}
		count.Add(line)
	}
	readInput := readEntries
	if *plain {
		readInput = readLines
	}
	if err := readInput(stdin, add); err != nil {
		_, _ = fmt.Fprintf(stderr, "cutcount: %v\n", err)
		return 2
	}

	qualifying, refused := count.Qualifying(), count.Refused()
	_, _ = fmt.Fprintf(stdout, "filter\t%s\n", filter)
	_, _ = fmt.Fprintf(stdout, "read\t%d lines; the filter finds %d: %d at a cut, %d at no cut, %d unread\n",
		read, found, lineTotal(qualifying)+lineTotal(refused), count.Uncut(), len(unread))
	writeRows(stdout, "qualifying rows (status below 400, 499 or 5xx)", qualifying)
	writeRows(stdout, "refused rows (status 400 to 498)", refused)
	code := 0
	if shadows != nil && !writePicks(stdout, stderr, shadows, qualifying, refused) {
		code = 1
	}
	for _, line := range unread {
		_, _ = fmt.Fprintf(stderr, "cutcount: not a request line: %s\n", line)
	}
	if len(unread) > 0 {
		code = 1
	}
	return code
}

// readEntries reads input as Cloud Logging's entries:list answers, one JSON object per page, and
// calls add with each entry's textPayload, the entry's insertId naming it.
func readEntries(input io.Reader, add func(source, text string)) error {
	decoder := json.NewDecoder(input)
	for page := 1; ; page++ {
		var answer struct {
			Entries []struct {
				InsertID    string `json:"insertId"`
				TextPayload string `json:"textPayload"`
			} `json:"entries"`
		}
		if err := decoder.Decode(&answer); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("read entries:list answer %d: %w", page, err)
		}
		for _, entry := range answer.Entries {
			add("entry "+entry.InsertID, entry.TextPayload)
		}
	}
}

// readLines reads input as one request line per line, and calls add with each line that is not
// empty, its number naming it.
func readLines(input io.Reader, add func(source, text string)) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for number := 1; scanner.Scan(); number++ {
		if text := scanner.Text(); text != "" {
			add("line "+strconv.Itoa(number), text)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read the request lines: %w", err)
	}
	return nil
}

// readShadows reads the map files at paths: each shadowed table a route binds at a cut, by the
// route's "<METHOD> <pattern>", over every file. A file that holds no bound_shadows line, and a
// bound_shadows line it cannot read, are errors. strangers names each table a line holds that is
// no shadowed table (asof.ShadowedTables), with the line, since a misspelt table of the audit file
// would bind no shadow and count toward no entity.
func readShadows(paths []string) (shadows map[string]map[string]bool, strangers []string, err error) {
	shadowed := asof.ShadowedTables()
	shadows = map[string]map[string]bool{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		held := 0
		for number, text := range strings.Split(string(data), "\n") {
			at := strings.Index(text, boundShadowsMarker)
			if at < 0 {
				continue
			}
			route, tables, err := parseBoundShadows(text[at+len(boundShadowsMarker):])
			if err != nil {
				return nil, nil, fmt.Errorf("%s:%d: %w: %s", path, number+1, err, text)
			}
			if shadows[route] == nil {
				shadows[route] = map[string]bool{}
			}
			for _, table := range tables {
				if !slices.Contains(shadowed, table) {
					strangers = append(strangers, fmt.Sprintf("%s:%d: %s is no shadowed table: %s", path, number+1, table, text))
				}
				shadows[route][table] = true
			}
			held++
		}
		if held == 0 {
			return nil, nil, fmt.Errorf("%s holds no %s line", path, strings.TrimSuffix(boundShadowsMarker, " route="))
		}
	}
	return shadows, strangers, nil
}

// parseBoundShadows reads what follows `bound_shadows route=` on a map line: the quoted route, a
// method and a pattern, then ` tables=` and the tables, comma-separated, none where the route
// bound no shadow.
func parseBoundShadows(rest string) (route string, tables []string, err error) {
	literal, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return "", nil, errors.New("its route is no quoted string")
	}
	if route, err = strconv.Unquote(literal); err != nil {
		return "", nil, errors.New("its route is no quoted string")
	}
	if method, pattern, found := strings.Cut(route, " "); !found || method == "" || pattern == "" {
		return "", nil, fmt.Errorf("its route %q is no method and pattern", route)
	}
	list, found := strings.CutPrefix(rest[len(literal):], " tables=")
	if !found {
		return "", nil, errors.New("no tables= follows its route")
	}
	if list = strings.TrimSpace(list); list == "" {
		return route, nil, nil
	}
	tables = strings.Split(list, ",")
	if slices.Contains(tables, "") {
		return "", nil, fmt.Errorf("its tables %q name an empty table", list)
	}
	return route, tables, nil
}

// lineTotal is how many lines rows count.
func lineTotal(rows []accesslog.CutRow) int {
	total := 0
	for _, row := range rows {
		total += row.Lines
	}
	return total
}

// writeRows prints rows under title, one row per line, and their total.
func writeRows(stdout io.Writer, title string, rows []accesslog.CutRow) {
	_, _ = fmt.Fprintf(stdout, "\n%s\nmethod\troute\tcut\tstatus\tlines\n", title)
	for _, row := range rows {
		_, _ = fmt.Fprintf(stdout, "%s\t%s\t%s\t%d\t%d\n", row.Method, row.Route, row.Cut, row.Status, row.Lines)
	}
	_, _ = fmt.Fprintf(stdout, "total\t%d\n", lineTotal(rows))
}

// mapKey is the map's entry a counted method and route join on: the route's GET entry for a HEAD
// line, which the GET route's handler serves, and its own otherwise.
func mapKey(method, route string) string {
	if method == http.MethodHead {
		method = http.MethodGet
	}
	return method + " " + route
}

// writePicks joins each method and route of qualifying and refused on shadows and prints each
// one's tables, then the pick of the payload shadows' entities from the qualifying rows. It is
// false, and prints neither, when shadows holds no entry for a route of either, each of which it
// names on stderr.
func writePicks(stdout, stderr io.Writer, shadows map[string]map[string]bool, qualifying, refused []accesslog.CutRow) bool {
	type counted struct{ method, route string }
	var routes []counted
	for _, row := range slices.Concat(qualifying, refused) {
		if route := (counted{row.Method, row.Route}); !slices.Contains(routes, route) {
			routes = append(routes, route)
		}
	}
	complete := true
	for _, route := range routes {
		key := mapKey(route.method, route.route)
		if _, held := shadows[key]; held {
			continue
		}
		complete = false
		if own := route.method + " " + route.route; own != key {
			_, _ = fmt.Fprintf(stderr, "cutcount: the shadow map holds no route %s, which a %s line joins on (%s)\n", key, route.method, own)
		} else {
			_, _ = fmt.Fprintf(stderr, "cutcount: the shadow map holds no route %s, which the count saw\n", key)
		}
	}
	if !complete {
		return false
	}

	slices.SortFunc(routes, func(a, b counted) int {
		if c := strings.Compare(a.route, b.route); c != 0 {
			return c
		}
		return strings.Compare(a.method, b.method)
	})
	_, _ = fmt.Fprint(stdout, "\nroutes joined on the shadow map\nmethod\troute\tjoined on\ttables\n")
	for _, route := range routes {
		key := mapKey(route.method, route.route)
		_, _ = fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", route.method, route.route, key, strings.Join(slices.Sorted(maps.Keys(shadows[key])), ","))
	}

	var picks [len(payloadEntities)]int
	for _, row := range qualifying {
		tables := shadows[mapKey(row.Method, row.Route)]
		for index, entity := range payloadEntities {
			if tables[entity] {
				picks[index] += row.Lines
			}
		}
	}
	_, _ = fmt.Fprint(stdout, "\npicks of the payload shadows' entities\nentity\tqualifying\tpicked\n")
	for index, entity := range payloadEntities {
		picked := "not picked"
		if picks[index] >= 1 {
			picked = "picked"
		}
		_, _ = fmt.Fprintf(stdout, "%s\t%d\t%s\n", entity, picks[index], picked)
	}
	return true
}
