package dispatchsettings

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	cipherTokenFileVar = "CIPHER_TOKEN_FILE"
	sessionVar         = "AGENT_SECRETS_SESSION"
)

var (
	tokenFileExpiry  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$`)
	tokenFileReadCut = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,6})?(?:Z|[+-]\d{2}:\d{2})$`)
	tokenFileAccess  = regexp.MustCompile(`^[!-~]+$`)
	isoDateForm      = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(?:Z|([+-])(\d{2}):(\d{2}))$`)
)

func settingRequired(env Env, name, kind string) (string, error) {
	named := env.trimmed(name)
	if named == "" {
		return "", newSettingError(name + " is required by " + identityVar + "=" + kind)
	}
	return named, nil
}

type tokenFileReader struct {
	path    string
	name    string
	key     *dpopKey
	session string
	held    *hookkit.Held
}

func tokenFileClient(env Env, own string, read *readTrade, held *hookkit.Held) (*tokenFileReader, error) {
	path, err := settingRequired(env, cipherTokenFileVar, identityTokenFile)
	if err != nil {
		return nil, err
	}
	session, err := settingRequired(env, sessionVar, identityTokenFile)
	if err != nil {
		return nil, err
	}
	if mine := hookkit.TrimJS(own); mine != "" && mine != session {
		return nil, errors.New("token file " + cipherTokenFileVar + " cannot serve a different session")
	}
	dir, err := settingRequired(env, keyDirVar, identityTokenFile)
	if err != nil {
		return nil, err
	}
	key, err := roleKey(dir)
	if err != nil {
		return nil, err
	}
	return newTokenFileReader(path, key, session, read, held)
}

func newTokenFileReader(path string, key *dpopKey, session string, read *readTrade, held *hookkit.Held) (*tokenFileReader, error) {
	base := nodeBasename(path)
	if base == "read.json" || (strings.HasPrefix(base, "read-as-of-") && strings.HasSuffix(base, ".json")) {
		return nil, errors.New(cipherTokenFileVar + " uses a basename reserved for restricted credentials")
	}
	reader := &tokenFileReader{path: path, name: cipherTokenFileVar, key: key, session: session, held: held}
	if read == nil {
		return reader, nil
	}
	if read.asOf != "" {
		if _, ok := isoDateMs(read.asOf); !tokenFileReadCut.MatchString(read.asOf) || !ok {
			return nil, errors.New("token-file as-of cut must be an RFC 3339 read cut with at most six fractional digits")
		}
		reader.name = "read-as-of-" + read.asOf + ".json"
	} else {
		reader.name = "read.json"
	}
	reader.path = filepath.Join(nodeDirname(path), reader.name)
	return reader, nil
}

func (r *tokenFileReader) token(ctx context.Context) (string, error) {
	if ctx.Err() != nil {
		return "", ctxAbort(ctx)
	}
	raw, err := os.ReadFile(r.path)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctxAbort(ctx)
		}
		return "", errors.New("read token file " + r.name + ": " + readErrorCode(err))
	}
	return r.parse(decodeUTF8(raw))
}

func (r *tokenFileReader) parse(text string) (string, error) {
	malformed := errors.New("token file " + r.name + " does not hold a DPoP access token with an RFC 3339 expiry")
	value, err := hookkit.DecodeJS([]byte(text))
	if err != nil {
		return "", malformed
	}
	var object hookkit.Object
	switch typed := value.(type) {
	case hookkit.Object:
		object = typed
	case []any:
	default:
		return "", malformed
	}
	field := func(name string) (any, bool) { return object.Get(name) }
	accessToken, _ := field("access_token")
	tokenType, _ := field("token_type")
	expiresAt, _ := field("expires_at")
	access, accessOK := accessToken.(string)
	expiry, expiryOK := expiresAt.(string)
	if !accessOK || !tokenFileAccess.MatchString(access) || tokenType != tokenTypeDPoP || !expiryOK || !tokenFileExpiry.MatchString(expiry) {
		return "", malformed
	}
	for _, name := range []string{"envoy_path", "envoy_path_problem", "envoy_list_differs"} {
		if given, ok := field(name); ok && given != nil {
			if _, isText := given.(string); !isText {
				return "", malformed
			}
		}
	}
	if place, ok := field("envoy_path_place"); ok && place != nil && !isPathPlace(place) {
		return "", malformed
	}
	expiryMs, ok := isoDateMs(expiry)
	if !ok {
		return "", malformed
	}
	session, _ := field("session")
	if owner, isText := session.(string); !isText || owner != r.session {
		return "", errors.New("token file " + r.name + " belongs to a different or missing session")
	}
	if expiryMs <= float64(time.Now().UnixMilli()) {
		return "", errors.New("token file " + r.name + " holds an expired token")
	}
	return holding(r.held, access), nil
}

func isPathPlace(value any) bool {
	number, ok := value.(float64)
	return ok && number >= 0 && number <= 9007199254740991 && number == math.Trunc(number)
}

func isoDateMs(text string) (float64, bool) {
	parts := isoDateForm.FindStringSubmatch(text)
	if parts == nil {
		return 0, false
	}
	number := func(part string) int {
		n, _ := strconv.Atoi(part)
		return n
	}
	year, month, day := number(parts[1]), number(parts[2]), number(parts[3])
	hour, minute, second := number(parts[4]), number(parts[5]), number(parts[6])
	millis := 0
	if fraction := parts[7]; fraction != "" {
		millis = number((fraction + "00")[:3])
	}
	if month < 1 || month > 12 || day < 1 || day > 31 || hour > 24 || minute > 59 || second > 59 {
		return 0, false
	}
	if hour == 24 && (minute != 0 || second != 0 || millis != 0) {
		return 0, false
	}
	offset := 0
	if parts[8] != "" {
		zoneHour, zoneMinute := number(parts[9]), number(parts[10])
		if zoneHour > 23 || zoneMinute > 59 {
			return 0, false
		}
		offset = zoneHour*60 + zoneMinute
		if parts[8] == "-" {
			offset = -offset
		}
	}
	at := time.Date(year, time.Month(month), day, hour, minute-offset, second, millis*int(time.Millisecond), time.UTC)
	return float64(at.UnixMilli()), true
}

func nodeBasename(path string) string {
	trimmed := strings.TrimRight(path, "/")
	if trimmed == "" {
		return ""
	}
	return trimmed[strings.LastIndexByte(trimmed, '/')+1:]
}

func nodeDirname(path string) string {
	if path == "" {
		return "."
	}
	trimmed := strings.TrimRight(path, "/")
	if trimmed == "" {
		return "/"
	}
	cut := strings.LastIndexByte(trimmed, '/')
	switch {
	case cut < 0:
		return "."
	case cut == 0:
		return "/"
	}
	return strings.TrimRight(trimmed[:cut], "/")
}
