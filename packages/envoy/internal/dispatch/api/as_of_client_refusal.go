package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/metrics"
)

// A read at a cut can leave out the kind of an issue's document, where no record at the cut gives
// whether it was a document, a file or an image then (asof.ArtifactKindsNotGivenStatement). A host
// plugin's release before its first fixed one reads such an answer wrong, as a document whose text
// it shows, so such a read refuses those clients 400 AS_OF_CLIENT_NOT_SERVED, with a message that
// names the plugin, its first fixed release and how to update it, and counts and logs each refusal
// (refuseOldClientAtCut). Every other client is served as before. The client is read from the
// request's User-Agent (asOfClientOf). The reads that can give such an answer are those whose
// entries in asof.AbsentFields carry its reason, and each says so in what it answers at a cut
// (asOfClientRefusalAtACut).

// The client and the form a User-Agent names (asOfClientOf), as the refusal's counter names them:
// the client is a plugin's name or unnamed, and the form is the plugin's own User-Agent, its hooks',
// its dispatch command's, Bun's default, or a build from source.
const (
	asOfClientUnnamed = "unnamed"

	asOfFormPlugin   = "plugin"
	asOfFormHooks    = "hooks"
	asOfFormDispatch = "dispatch"
	asOfFormBun      = "bun"
	asOfFormSource   = "source"
)

// asOfSourceCommand is the User-Agent of the dispatch command run from a checkout, which no
// release built (DISPATCH_COMMAND_SOURCE_USER_AGENT in packages/envoy-client).
const asOfSourceCommand = "dispatch/0.0.0-dev (source)"

// asOfCommandPackage is what the dispatch command's User-Agent puts before the name of the plugin
// that ships it: dispatch/<release> (@sjawhar/<plugin>).
const asOfCommandPackage = "(@sjawhar/"

// asOfClientPlugin is a host plugin whose releases before firstFixed read an answer at a cut that
// leaves out the kind of a document wrong.
type asOfClientPlugin struct {
	// name is the plugin's name in its User-Agent, <name>/<release>, and in its dispatch
	// command's.
	name string
	// firstFixed is the first release that reads such an answer right: major, minor and patch.
	firstFixed [3]int
	// source is the version a build from source names, its committed manifest's. No release of
	// the plugin sends it, so the header cannot show whether the build reads such an answer right.
	source string
	// hooks is whether the plugin's hooks name themselves apart, <name>-hooks/<release>.
	hooks bool
	// commands update the plugin, and reinstall is whether they install it again.
	commands  string
	reinstall bool
}

// asOfClientPlugins are the plugins a refused client can name.
var asOfClientPlugins = []asOfClientPlugin{
	{name: "pi-envoy", firstFixed: [3]int{21, 107, 1}, source: "16.12.1",
		commands: "omp plugin install @sjawhar/pi-envoy"},
	{name: "claude-envoy", firstFixed: [3]int{6, 110, 1}, source: "1.0.0", hooks: true,
		commands: "claude plugin marketplace update legion-plugins, then claude plugin update claude-envoy@legion-plugins"},
	{name: "codex-envoy", firstFixed: [3]int{6, 110, 1}, source: "1.0.0", hooks: true,
		commands: "codex plugin marketplace add cybermonklabs/legion, then codex plugin add codex-envoy@legion-plugins", reinstall: true},
}

// release is the plugin's first fixed release as a User-Agent names it.
func (p *asOfClientPlugin) release() string {
	return strconv.Itoa(p.firstFixed[0]) + "." + strconv.Itoa(p.firstFixed[1]) + "." + strconv.Itoa(p.firstFixed[2])
}

// asOfFixedReleases names each plugin with its first fixed release, the last joined by
// conjunction: "pi-envoy 21.107.1, claude-envoy 6.110.1 or codex-envoy 6.110.1".
func asOfFixedReleases(conjunction string) string {
	var releases strings.Builder
	for index := range asOfClientPlugins {
		switch {
		case index == 0:
		case index == len(asOfClientPlugins)-1:
			releases.WriteString(" " + conjunction + " ")
		default:
			releases.WriteString(", ")
		}
		releases.WriteString(asOfClientPlugins[index].name + " " + asOfClientPlugins[index].release())
	}
	return releases.String()
}

// asOfClientRefusalAtACut is the sentence that each read that can leave out the kind of a document
// adds to what it answers at a cut (readEntry.AtACut), so the route index and the OpenAPI document
// name the refusal on those reads and no other.
var asOfClientRefusalAtACut = "400 " + contracts.DispatchAsOfClientNotServed + ": where the answer at a cut would leave out the kind of a document, " +
	"a client whose User-Agent names a release before " + asOfFixedReleases("or") + ", a build of one from source, or Bun's default alone is refused, " +
	"with a message that names its plugin's first fixed release and how to update it."

// asOfUnknownKind is what every refusal's message says first.
const asOfUnknownKind = "this read at a past time leaves out the kind of a document"

// asOfUnnamedClientMessage is the refusal's message to a client that names no plugin: Bun's
// default User-Agent, which every plugin release sent before the plugins named themselves, and the
// dispatch command run from a checkout. It names every plugin, since the header does not say which
// one runs the client.
var asOfUnnamedClientMessage = func() string {
	updates := make([]string, len(asOfClientPlugins))
	for index := range asOfClientPlugins {
		updates[index] = asOfClientPlugins[index].name + ": " + asOfClientPlugins[index].commands
	}
	return asOfUnknownKind + ", which the Envoy plugins read right only from " + asOfFixedReleases("and") +
		" on, and this client names none of their releases: update the plugin that runs it (" + strings.Join(updates, "; ") +
		"), or, for a program that is no Envoy plugin, send a User-Agent that names it"
}()

// asOfClient is what a request's User-Agent says of its client (asOfClientOf): the plugin it
// names, or unnamed, and its form, both empty where the header names no plugin and is not Bun's
// default; and whether a read at a cut that leaves out the kind of a document refuses it.
type asOfClient struct {
	client, form string
	refused      bool
	// plugin is the plugin the header names, nil where it names none.
	plugin *asOfClientPlugin
}

// message is the refusal's message to the client: the plugin it names, that plugin's first fixed
// release and how to update it.
func (c asOfClient) message() string {
	if c.plugin == nil {
		return asOfUnnamedClientMessage
	}
	// fmt.Sprintf, not a + chain: a chain whose literal ends in "update " before a name reads to the
	// item-row census as an UPDATE of a table it cannot spell (unspelledTableWrites).
	update := fmt.Sprintf("update %s with ", c.plugin.name)
	if c.plugin.reinstall {
		update = fmt.Sprintf("install %s again with ", c.plugin.name)
	}
	return asOfUnknownKind + ", which " + c.plugin.name + " reads right only from release " + c.plugin.release() +
		" on, and this client names an older " + c.plugin.name + " or a build from source: " + update + c.plugin.commands
}

// asOfClientOf reads a request's User-Agent. It refuses a plugin's release before its first fixed
// one, in each form a plugin names itself: the plugin's own, <plugin>/<release>, its hooks',
// <plugin>-hooks/<release>, and its dispatch command's, dispatch/<release> (@sjawhar/<plugin>). It
// refuses a build from source, which names its manifest's version in each of those forms or is
// the dispatch command run from a checkout (asOfSourceCommand), and Bun's default, Bun/<version>
// alone, which every plugin release sent before the plugins named themselves. It serves every
// other client: a release that does not read as numbers (releaseBefore), an empty header, a
// browser, and any other name.
func asOfClientOf(userAgent string) asOfClient {
	if userAgent == asOfSourceCommand {
		return asOfClient{client: asOfClientUnnamed, form: asOfFormSource, refused: true}
	}
	product, release, named := strings.Cut(userAgent, "/")
	if !named {
		return asOfClient{}
	}
	form := asOfFormPlugin
	switch {
	case product == "Bun":
		if strings.ContainsRune(release, ' ') {
			return asOfClient{}
		}
		return asOfClient{client: asOfClientUnnamed, form: asOfFormBun, refused: true}
	case product == "dispatch":
		var command string
		release, command, _ = strings.Cut(release, " ")
		if !strings.HasPrefix(command, asOfCommandPackage) || !strings.HasSuffix(command, ")") {
			return asOfClient{}
		}
		product, form = command[len(asOfCommandPackage):len(command)-1], asOfFormDispatch
	case strings.HasSuffix(product, "-hooks"):
		product, form = strings.TrimSuffix(product, "-hooks"), asOfFormHooks
	}
	index := slices.IndexFunc(asOfClientPlugins, func(plugin asOfClientPlugin) bool {
		return plugin.name == product && (form != asOfFormHooks || plugin.hooks)
	})
	if index < 0 {
		return asOfClient{}
	}
	plugin := &asOfClientPlugins[index]
	if release == plugin.source {
		return asOfClient{client: plugin.name, form: asOfFormSource, refused: true, plugin: plugin}
	}
	return asOfClient{client: plugin.name, form: form, refused: releaseBefore(release, plugin.firstFixed), plugin: plugin}
}

// releaseBefore reports whether release, as a User-Agent names it, is a release before floor. A
// release that does not read as numbers (clientRelease) is not, so its client is served.
func releaseBefore(release string, floor [3]int) bool {
	numbers, read := clientRelease(release)
	return read && slices.Compare(numbers[:], floor[:]) < 0
}

// clientRelease reads release's first three dot-separated numbers, each up to its first character
// that is no digit, as the listener reads a plugin's version (versionPart in cmd/listener): a
// prerelease or a build suffix is left out, and so is a fourth number. It reports false for a
// release that does not hold three such numbers.
func clientRelease(release string) ([3]int, bool) {
	var numbers [3]int
	rest := release
	for index := range numbers {
		var digits string
		digits, rest, _ = strings.Cut(rest, ".")
		if end := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); end >= 0 {
			digits = digits[:end]
		}
		number, err := strconv.Atoi(digits)
		if err != nil {
			return numbers, false
		}
		numbers[index] = number
	}
	return numbers, true
}

// asOfClientRefusalsMetric is the counter of the reads at a cut refused to an old client,
// labelled client (pi-envoy, claude-envoy, codex-envoy or unnamed) and form (plugin, hooks,
// dispatch, bun or source).
const asOfClientRefusalsMetric = "envoy_dispatch_as_of_client_refusals_total"

// asOfClientRefusalMessage is the INFO line each such refusal logs.
const asOfClientRefusalMessage = "dispatch: a read at a past time that leaves out the kind of a document was refused to an old client"

// registerAsOfClientRefusals adds the counter to registry and answers it. A nil registry, as this
// package's tests run, adds none and answers nil, which counts nothing (metrics.Counter.Add).
func registerAsOfClientRefusals(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(asOfClientRefusalsMetric,
		"Reads at a past time that would leave out the kind of a document, refused 400 "+contracts.DispatchAsOfClientNotServed+
			" to a client whose User-Agent names a release that reads such an answer wrong, by client (pi-envoy, claude-envoy, codex-envoy or unnamed) and form (plugin, hooks, dispatch, bun or source)")
}

// refuseOldClientAtCut is the refusal of the read at the cut ctx carries whose answer would leave
// out the kind of each document of kindUnknown (documentsAtTheCut, inboxAtTheCut) to a client
// that reads such an answer wrong (asOfClientOf): 400 AS_OF_CLIENT_NOT_SERVED, which its handler
// returns through writeHandlerError. The refusal carries neither Dispatch-As-Of nor
// Dispatch-As-Of-Absent, whatever members the read named before it (issueAtTheCut names some
// before documentsAtTheCut runs): the writer of the answer (serveAtCut) writes them on an answer
// alone. That writer holds the request's route and User-Agent, so a cut from as_of and one from
// a token are refused alike. Each refusal is counted, and logged with the route, the client, the
// form and the User-Agent clipped as the request's line clips it. It answers nil where kindUnknown
// is empty, for a request served at no cut, and for every other client.
func (s *server) refuseOldClientAtCut(ctx context.Context, kindUnknown map[string]bool) error {
	if len(kindUnknown) == 0 {
		return nil
	}
	answer, _ := ctx.Value(pastAnswerKey{}).(*pastAnswer)
	if answer == nil {
		return nil
	}
	client := asOfClientOf(answer.userAgent)
	if !client.refused {
		return nil
	}
	s.asOfClientRefusals.Inc([2]string{"client", client.client}, [2]string{"form", client.form})
	slog.Info(asOfClientRefusalMessage, "route", answer.route, "client", client.client, "form", client.form,
		"user_agent", accesslog.Clip(answer.userAgent))
	return &apiError{code: apicode.AsOfClientNotServed, message: client.message()}
}
