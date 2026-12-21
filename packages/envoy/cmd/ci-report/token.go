package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// resultsAudience names the variable that holds the audience of a new token of the job: the
// config's audience, which the action's step report sets beside resultsToken, and for which it
// asked GitHub for the token it gives the reporter.
const resultsAudience = "DISPATCH_RESULTS_AUDIENCE"

// renewMargin is how much longer than callBound the token a call presents must last on the
// runner's clock: Dispatch judges a token's exp on its own clock, which the runner's may be
// behind.
const renewMargin = 30 * time.Second

// tokenRequestBound is how long one request of a new token may take, as long as the action gives
// each of its own requests of GitHub (curl --max-time 30).
const tokenRequestBound = 30 * time.Second

// tokenAnswerLimit is the most of the token endpoint's answer the reporter reads: a token and a
// count, a few KiB.
const tokenAnswerLimit = 64 << 10

// jobToken is the results credential the reporter hands each dispatch command in resultsToken, and
// each value it has held there in the run. A job's own GitHub Actions token lives five minutes,
// and a run of many calls, or of calls that wait out the retries of their one bound, outlasts it:
// so where the value reads as a JWT whose exp the reporter reads (jwtExpiry), it asks GitHub's
// token endpoint for a new token before each call that the token held would not outlast by
// renewMargin (forCall). Any other value, the result grant's placeholder among them, is never
// renewed: the airlock puts the run's results token in its place.
type jobToken struct {
	// exp is the exp of the token held, and zero where the reporter reads none: such a value is
	// never renewed.
	exp time.Time
	// url, bearer and audience are GitHub's token request of the job (oidcRequest) and the
	// audience of the token the reporter asks for (resultsAudience).
	url, bearer, audience string
	client                *http.Client
	// held is each value of the run, which a why holds as redacted.
	held []string
}

// newJobToken is the job's token as getenv reads it, renewed through client.
func newJobToken(getenv func(string) string, client *http.Client) *jobToken {
	value := getenv(resultsToken)
	exp, _ := jwtExpiry(value)
	return &jobToken{
		exp: exp, held: []string{value}, client: client,
		url: getenv(oidcRequest[0]), bearer: getenv(oidcRequest[1]), audience: getenv(resultsAudience),
	}
}

// forCall answers the environment of a call that starts at now: env as it is while the token held
// lasts callBound and renewMargin past now, and otherwise env with resultsToken set to a new token
// of the job (renew).
func (j *jobToken) forCall(env []string, now time.Time, stderr io.Writer) ([]string, error) {
	renewed, err := j.renew(context.Background(), now, stderr)
	if err != nil {
		return nil, err
	}
	if !renewed {
		return env, nil
	}
	env = slices.DeleteFunc(slices.Clone(env), func(variable string) bool {
		return strings.HasPrefix(variable, resultsToken+"=")
	})
	return append(env, resultsToken+"="+j.current()), nil
}

// forRequest is the token a Bazel report presents, renewing it within ctx when the current
// token would not outlast callBound and renewMargin.
func (j *jobToken) forRequest(ctx context.Context, now time.Time, stderr io.Writer) (string, error) {
	if _, err := j.renew(ctx, now, stderr); err != nil {
		return "", err
	}
	return j.current(), nil
}

// current is the value the run holds now: the last token renew got, else the one it started with.
func (j *jobToken) current() string { return j.held[len(j.held)-1] }

// renew asks GitHub's token endpoint for a new token of the job (request) where the token held
// would not last callBound and renewMargin past now, keeps it for every later call, and answers
// whether it did. It writes the new token's mask on stderr before the token reaches any call,
// since standard output holds the JSON lines alone and the runner reads a workflow command on
// either stream, and then a line that names both exps. A request that fails is its error, which
// names the token endpoint, and a later call asks again.
func (j *jobToken) renew(ctx context.Context, now time.Time, stderr io.Writer) (bool, error) {
	if j.exp.IsZero() || j.exp.Sub(now) >= callBound+renewMargin {
		return false, nil
	}
	token, exp, err := j.request(ctx)
	if err != nil {
		return false, fmt.Errorf("the job's token expires at %s, less than %s after the call starts, and the request of a new one from GitHub's token endpoint failed: %w; no new write was sent, and a later check's call asks again",
			j.exp.UTC().Format(time.RFC3339), callBound+renewMargin, err)
	}
	fmt.Fprintf(stderr, "::add-mask::%s\n", token)
	say(stderr, "the job's token expires at %s, less than %s after the call starts, so GitHub's token endpoint gave a new one, which expires at %s",
		j.exp.UTC().Format(time.RFC3339), callBound+renewMargin, exp.UTC().Format(time.RFC3339))
	j.exp, j.held = exp, append(j.held, token)
	return true, nil
}

// request asks GitHub's token endpoint for a new token of the job for j.audience, as GitHub's
// toolkit asks (getIDToken in @actions/core): a GET of j.url with the audience added to its query
// and j.bearer as its bearer, answered {"value":"<token>"}. It answers the token and its exp, and
// refuses a token from which it reads no exp, since forCall could not tell when to renew it. No
// error holds the bearer or a token.
func (j *jobToken) request(parent context.Context) (string, time.Time, error) {
	for _, setting := range [][2]string{{oidcRequest[0], j.url}, {oidcRequest[1], j.bearer}, {resultsAudience, j.audience}} {
		if setting[1] == "" {
			return "", time.Time{}, fmt.Errorf("%s is empty or not set", setting[0])
		}
	}
	endpoint, err := url.Parse(j.url)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("%s does not read as a URL", oidcRequest[0])
	}
	query := endpoint.Query()
	query.Set("audience", j.audience)
	endpoint.RawQuery = query.Encode()
	ctx, cancel := context.WithTimeout(parent, tokenRequestBound)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", time.Time{}, err
	}
	request.Header.Set("Authorization", "Bearer "+j.bearer)
	request.Header.Set("Accept", "application/json")
	answer, err := j.client.Do(request)
	if err != nil {
		if parent.Err() != nil {
			return "", time.Time{}, errors.New("the report deadline passed before it answered")
		}
		if ctx.Err() != nil {
			return "", time.Time{}, fmt.Errorf("it gave no answer within %s", tokenRequestBound)
		}
		// A url.Error quotes the whole URL, and the audience in its query is the config's, which
		// the runner masks in the log and not in the action's file of lines.
		if urlError, ok := errors.AsType[*url.Error](err); ok {
			err = urlError.Err
		}
		return "", time.Time{}, err
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return "", time.Time{}, fmt.Errorf("it answered %s", answer.Status)
	}
	var body struct {
		Value string `json:"value"`
	}
	if err := json.NewDecoder(io.LimitReader(answer.Body, tokenAnswerLimit)).Decode(&body); err != nil || body.Value == "" {
		return "", time.Time{}, errors.New("it answered no token")
	}
	exp, ok := jwtExpiry(body.Value)
	if !ok {
		return "", time.Time{}, errors.New("it answered a token that reads as no JWT with an exp")
	}
	return body.Value, exp, nil
}

// redact is why with redacted in place of each copy of each value the run held.
func (j *jobToken) redact(why string) string {
	for _, value := range j.held {
		why = withoutToken(why, value)
	}
	return why
}

// jwtExpiry is the exp of token where it reads as a JWT as the dispatch command reads one, which
// sends such a value as a bearer (readsAsJwt in packages/envoy-client/src/results-credential.ts):
// three base64url parts, whose header and payload decode to JSON objects, the payload holding an
// iss; and whose exp is a whole number of seconds. Nothing is verified: Dispatch alone decides
// whether a token is GitHub's.
func jwtExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || slices.ContainsFunc(parts, func(part string) bool {
		return part == "" || strings.ContainsFunc(part, func(r rune) bool {
			return !('A' <= r && r <= 'Z' || 'a' <= r && r <= 'z' || '0' <= r && r <= '9' || r == '-' || r == '_')
		})
	}) {
		return time.Time{}, false
	}
	var objects [2]map[string]json.RawMessage
	for i := range objects {
		decoded, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil || json.Unmarshal(decoded, &objects[i]) != nil || objects[i] == nil {
			return time.Time{}, false
		}
	}
	var exp *int64
	if _, ok := objects[1]["iss"]; !ok || json.Unmarshal(objects[1]["exp"], &exp) != nil || exp == nil {
		return time.Time{}, false
	}
	return time.Unix(*exp, 0), true
}
