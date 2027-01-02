// Package envoysettings reads the settings the envoy command and its library callers reach Envoy
// with: which envoy.json is read and why, whether Envoy is on, the listener's URL, where the bearer
// comes from, and the kind of NATS seed. It reads no process environment itself: the caller passes
// a lookup function. It prints nothing and returns typed values and errors that never hold a
// secret.
//
// The envoy.json path is the first of: the caller's explicit path (the command's --config);
// ENVOY_CONFIG_FILE; PI_CODING_AGENT_DIR/envoy.json when OMP_PROFILE is set to a profile other than
// default; CLAUDE_CONFIG_DIR/envoy.json when CLAUDE_CODE_CHILD_SESSION is 1; OPENCODE_CONFIG_DIR/envoy.json;
// XDG_CONFIG_HOME/legion/envoy.json; HOME/.config/legion/envoy.json. A variable that is set but empty
// is skipped, and a variable the chain selects must hold an absolute path.
//
// Envoy is on when the file sets envoy.enabled to true, or, with no enabled key, when ENVOY_URL is
// set or ENVOY_NATS_URL names a NATS server. envoy.enabled false turns it off whatever the
// variables say. The file's envoy.url and envoy.token count only when the file turns Envoy on. The
// listener URL is ENVOY_URL, else (with envoy.enabled true) envoy.url, else http://127.0.0.1:9020,
// without trailing slashes. The bearer is ENVOY_TOKEN_FILE's file, else ENVOY_TOKEN, else envoy.token
// (a literal, or !command run by sh -c in the file's directory with a 10 s bound, whose one line of
// output is the token); envoy.token goes only to the origin of the file's own listener. URLs are read
// as a web browser reads them (the WHATWG URL standard), so origins compare as a browser compares them.
package envoysettings

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// DefaultURL is the listener a session reaches when nothing names another.
const DefaultURL = "http://127.0.0.1:9020"

// Settings is the settings answer. Its fields hold no secret; Bearer and CheckSeed resolve the
// secrets on demand, and Listener gives the listener's URL with its user information.
//
// Path is the envoy.json read, and PathSource the variable that chose it, or "--config".
// FileFound is false when no file exists at Path. Enabled says whether Envoy is on; EnabledBy
// names what turned it on ("envoy.enabled", "ENVOY_URL" or "ENVOY_NATS_URL"), and OffReason says
// why it is off. URL is the listener's URL as a web browser reads it, with no user information,
// the scheme and host in lower case, no default port and no trailing slash, and URLSource
// "ENVOY_URL", "envoy.url" or "default"; both are empty when Envoy is off. BearerSource is
// "ENVOY_TOKEN_FILE", "ENVOY_TOKEN", "envoy.token", or empty for no bearer. BearerKind is "none"
// (no bearer), "file" (ENVOY_TOKEN_FILE), "literal" (ENVOY_TOKEN or a literal envoy.token),
// "command" (an envoy.token that starts with !) or "empty" (an empty envoy.token, which cannot be
// sent). SeedKind is envoy.natsSeed's kind: "none", "empty", "literal" or "command". NatsURLs is
// envoy.natsUrls, each entry trimmed. Ignored lists each member of envoy.json that the reader does
// not know and ignores; envoy config check names them.
// InboundSource names ENVOY_INBOUND or envoy.inbound, or is empty if neither sets Inbound.
// NativeNatsURLs holds the list from ENVOY_NATIVE_NATS_URL when that names servers, else from envoy.nativeNatsUrls.
type Settings struct {
	Path           string
	PathSource     string
	FileFound      bool
	Enabled        bool
	EnabledBy      string
	OffReason      string
	URL            string
	URLSource      string
	BearerSource   string
	BearerKind     string
	SeedKind       string
	NatsURLs       []string
	Ignored        []Problem
	Inbound        string
	InboundSource  string
	NativeNatsURLs []string

	secrets *secrets
}

// Listener is the listener's URL: URL with the user information that ENVOY_URL or envoy.url
// names, which can hold a password. Send it only to the listener, and show it only through its
// Redacted method. It is nil when Envoy is off.
func (s Settings) Listener() *url.URL {
	if s.secrets == nil || s.secrets.listener == nil {
		return nil
	}
	listener := *s.secrets.listener
	return &listener
}

// Proxy is the proxy that the calls to the listener go through, or nil to go direct, chosen
// from the caller's lookup as curl chooses it: a loopback listener (localhost in any letter case,
// 127.0.0.0/8 or ::1) goes direct; otherwise no_proxy or NO_PROXY, matched in any letter case,
// sends it direct, an http listener goes through http_proxy (never HTTP_PROXY), an https listener
// through https_proxy or HTTPS_PROXY, and either through all_proxy or ALL_PROXY when no other is
// set. The process environment is never read.
func (s Settings) Proxy() *url.URL {
	if s.secrets == nil || s.secrets.proxy == nil {
		return nil
	}
	proxy := *s.secrets.proxy
	return &proxy
}

// String describes the settings without any secret.
func (s Settings) String() string {
	return fmt.Sprintf("envoysettings.Settings{Path: %q, PathSource: %q, FileFound: %t, Enabled: %t, EnabledBy: %q, OffReason: %q, URL: %q, URLSource: %q, BearerSource: %q, BearerKind: %q, SeedKind: %q, NatsURLs: %q}",
		s.Path, s.PathSource, s.FileFound, s.Enabled, s.EnabledBy, s.OffReason, s.URL, s.URLSource, s.BearerSource, s.BearerKind, s.SeedKind, s.NatsURLs)
}

// GoString describes the settings without any secret.
func (s Settings) GoString() string { return s.String() }

// Problem is one reason envoy.json is refused: the field (a dotted path, or empty for the whole
// file) and the reason.
type Problem struct {
	Field  string
	Reason string
}

// String is the problem as "field: reason", the issue form of the envoy.json fixture set, in which
// a problem of the whole file reads ": reason".
func (p Problem) String() string { return p.Field + ": " + p.Reason }

// FileError is a refused envoy.json, with every problem found.
type FileError struct {
	Path     string
	Problems []Problem
}

func (e *FileError) Error() string {
	problems := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		if p.Field == "" {
			problems[i] = p.Reason
		} else {
			problems[i] = p.String()
		}
	}
	return e.Path + ": " + strings.Join(problems, "; ")
}

// Error is a refused setting: Field is a variable or a field of the file at Path (empty for a
// variable), and Reason never holds the setting's value.
type Error struct {
	Path   string
	Field  string
	Reason string
}

func (e *Error) Error() string {
	if e.Path == "" {
		return e.Field + ": " + e.Reason
	}
	return e.Path + ": " + e.Field + ": " + e.Reason
}

// Load chooses envoy.json (explicit, when not empty, replaces the chain), reads and checks it, and
// works out the settings answer. It runs no command and reads no token file: Bearer and CheckSeed
// do that.
func Load(lookup func(string) (string, bool), explicit string) (Settings, error) {
	get := func(key string) string {
		value, _ := lookup(key)
		return value
	}
	s := Settings{BearerKind: "none"}
	var err error
	if s.Path, s.PathSource, err = configPath(get, explicit); err != nil {
		return Settings{}, err
	}
	file, err := readFile(s.Path)
	if err != nil {
		return Settings{}, err
	}
	s.FileFound = file.found
	s.NatsURLs = file.natsURLs
	s.Ignored = file.ignored
	s.NativeNatsURLs = file.nativeNatsURLs
	if named := namedNatsServers(get("ENVOY_NATIVE_NATS_URL")); len(named) > 0 {
		s.NativeNatsURLs = named
	}
	if inbound := get("ENVOY_INBOUND"); inbound != "" {
		s.Inbound, s.InboundSource = inbound, "ENVOY_INBOUND"
	} else if file.inbound != nil {
		s.Inbound, s.InboundSource = *file.inbound, "envoy.inbound"
	}
	s.SeedKind = file.seed.kind()
	s.secrets = &secrets{path: s.Path, seed: file.seed}
	named := get("ENVOY_URL")
	switch {
	case file.enabled != nil && !*file.enabled:
		s.OffReason = s.Path + " sets envoy.enabled to false: Envoy is off"
		return s, nil
	case file.enabled != nil:
		s.EnabledBy = "envoy.enabled"
		s.URL, s.URLSource = DefaultURL, "default"
		if file.url != "" {
			s.URL, s.URLSource = file.url, "envoy.url"
		}
	case named != "":
		s.EnabledBy = "ENVOY_URL"
	case hasNATSServer(get("ENVOY_NATS_URL")):
		s.EnabledBy = "ENVOY_NATS_URL"
		s.URL, s.URLSource = DefaultURL, "default"
	case !file.found:
		s.OffReason = "no envoy.json at " + s.Path + ", and neither ENVOY_URL nor ENVOY_NATS_URL is set: Envoy is off"
		return s, nil
	default:
		s.OffReason = s.Path + " has no enabled envoy section, and neither ENVOY_URL nor ENVOY_NATS_URL is set: Envoy is off"
		return s, nil
	}
	s.Enabled = true
	fileListener, _ := parseListener(s.URL)
	listener := fileListener
	if named != "" {
		var ok bool
		if listener, ok = parseListener(named); !ok {
			return Settings{}, &Error{Field: "ENVOY_URL", Reason: "must be an http or https URL"}
		}
		s.URLSource = "ENVOY_URL"
		s.secrets.namedOrigin = origin(listener)
	}
	s.secrets.fileOrigin = origin(fileListener)
	s.secrets.listener, s.secrets.proxy = listener, proxyFor(listener, get)
	shown := *listener
	shown.User = nil
	s.URL = shown.String()
	switch {
	case get("ENVOY_TOKEN_FILE") != "":
		s.BearerSource, s.BearerKind, s.secrets.tokenFile = "ENVOY_TOKEN_FILE", "file", get("ENVOY_TOKEN_FILE")
	case get("ENVOY_TOKEN") != "":
		s.BearerSource, s.BearerKind, s.secrets.envToken = "ENVOY_TOKEN", "literal", get("ENVOY_TOKEN")
	case file.enabled != nil && file.token.set:
		s.BearerSource, s.BearerKind, s.secrets.fileToken = "envoy.token", file.token.kind(), file.token
	}
	return s, nil
}

var pathChain = []struct {
	key, suffix string
	applies     func(get func(string) string) bool
}{
	{"ENVOY_CONFIG_FILE", "", nil},
	{"PI_CODING_AGENT_DIR", "envoy.json", func(get func(string) string) bool {
		return get("OMP_PROFILE") != "" && get("OMP_PROFILE") != "default"
	}},
	{"CLAUDE_CONFIG_DIR", "envoy.json", func(get func(string) string) bool { return get("CLAUDE_CODE_CHILD_SESSION") == "1" }},
	{"OPENCODE_CONFIG_DIR", "envoy.json", nil},
	{"XDG_CONFIG_HOME", filepath.Join("legion", "envoy.json"), nil},
	{"HOME", filepath.Join(".config", "legion", "envoy.json"), nil},
}

func configPath(get func(string) string, explicit string) (string, string, error) {
	if explicit != "" {
		return explicit, "--config", nil
	}
	for _, step := range pathChain {
		value := get(step.key)
		if value == "" || step.applies != nil && !step.applies(get) {
			continue
		}
		if !filepath.IsAbs(value) {
			return "", "", &Error{Field: step.key, Reason: "is not an absolute path"}
		}
		return filepath.Join(value, step.suffix), step.key, nil
	}
	return "", "", &Error{Field: "HOME", Reason: "is not set, and no other variable names an envoy.json"}
}

func readFile(path string) (fileSettings, error) {
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return fileSettings{seed: fileValue{field: "envoy.natsSeed"}}, nil
	default:
		return fileSettings{}, &FileError{Path: path, Problems: []Problem{{Reason: "could not be read"}}}
	}
	file, problems := decodeFile(data)
	if len(problems) > 0 {
		return fileSettings{}, &FileError{Path: path, Problems: problems}
	}
	file.found = true
	return file, nil
}

func hasNATSServer(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool { return r != ',' && !isJSWhitespace(r) })
}

func namedNatsServers(value string) []string {
	var urls []string
	for raw := range strings.SplitSeq(value, ",") {
		if url := trimJSWhitespace(raw); url != "" {
			urls = append(urls, url)
		}
	}
	return urls
}

type secrets struct {
	path        string
	tokenFile   string
	envToken    string
	fileToken   fileValue
	seed        fileValue
	namedOrigin string
	fileOrigin  string
	listener    *url.URL
	proxy       *url.URL

	mu   sync.Mutex
	kept *string
}
