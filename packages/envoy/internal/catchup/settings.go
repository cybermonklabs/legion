package catchup

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/topology"
)

// The settings of envoy-catchup's table (Settings), which ReadSettings alone reads.
const (
	// NATSURLsSetting is the store account's NATS servers, which every connection dials.
	NATSURLsSetting = "ENVOY_CATCHUP_NATS_URLS"
	// IdentitySetting is the catch-up identity the deployed grant of catchup-answer names: the
	// answering connection takes every answer to its own requests under that identity's reply
	// prefix, _INBOX_envoy.catchup.<identity>, the one inbox family that grant lets it subscribe.
	// The deployment that first runs catch-up sets it to the identity that grant names.
	IdentitySetting = "ENVOY_CATCHUP_IDENTITY"
	// NATSTokenFileSetting names the file holding the projected ServiceAccount token every
	// connection presents, read afresh at each CONNECT: as natscred.CatchupStoreUser for the
	// storage and pinned connections, and as natscred.CatchupAnswerUser for the answering one.
	NATSTokenFileSetting = "ENVOY_CATCHUP_NATS_TOKEN_FILE"
	// HealthPortSetting is the port /healthz, /readyz and /metrics are served on.
	HealthPortSetting = "ENVOY_CATCHUP_HEALTH_PORT"
	// ContextCapSetting is how many contexts one session may hold at once.
	ContextCapSetting = "ENVOY_CATCHUP_CONTEXT_CAP"
	// ReadBoundSetting is D, the longest the reads of one request run.
	ReadBoundSetting = "ENVOY_CATCHUP_READ_BOUND"
	// MaxQueueAgeSetting is Q, the oldest a queued request may be when a replica takes it and still
	// runs it.
	MaxQueueAgeSetting = "ENVOY_CATCHUP_MAX_QUEUE_AGE"
	// ResponseThresholdSetting is R, the response threshold of the session export: the setting the
	// export list names (listenerwire.CatchupSessionExports), so the export the store account
	// renders and the bound this program checks are one value.
	ResponseThresholdSetting = listenerwire.CatchupResponseThresholdSetting
	// PageBytesSetting is the byte bound of one stored-read page.
	PageBytesSetting = "ENVOY_CATCHUP_PAGE_BYTES"
	// DrainLimitSetting is how long a stop may take.
	DrainLimitSetting = "ENVOY_CATCHUP_DRAIN_LIMIT"
	// LandingWaitSetting is landing_wait, the longest a write waits for the record of a head value
	// to land in ENVOY_NOTIFICATIONS.
	LandingWaitSetting = "ENVOY_CATCHUP_LANDING_WAIT"
	// RequestTimeSetting is request_time, the bound on a context request's head-subject writes,
	// waits and resends included.
	RequestTimeSetting = "ENVOY_CATCHUP_REQUEST_TIME"
	// DispatchHealthURLSetting is the /healthz address of the stack's Dispatch, whose report of the
	// native removal step the start check reads (dispatchHealthStep).
	DispatchHealthURLSetting = "ENVOY_CATCHUP_DISPATCH_HEALTH_URL"
	// FollowsRateSetting is how many page requests of Dispatch's followers read a replica admits a
	// second on average, and the most it admits at once.
	FollowsRateSetting = "ENVOY_CATCHUP_FOLLOWS_RATE"
)

// The defaults and bounds of the table's rows. Settings writes each row's default and rule from
// them, and ReadSettings and Values.check hold each value to them.
const (
	defaultHealthPort = 8080
	// minContextCap is the parent design's "at least two simultaneous contexts".
	minContextCap      = 2
	defaultReadBound   = 5 * time.Minute
	defaultMaxQueueAge = 5 * time.Minute
	minMaxQueueAge     = time.Second
	// defaultResponseThreshold is the export list's own default of R.
	defaultResponseThreshold = time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond
	minResponseThreshold     = time.Second
	// A stop ends every wait and every context change at once and hands every held request back,
	// but a stored read admitted before it keeps its caller's bounds (storedReadCaller), which end
	// at the read's request_time at the latest (readBounds). drainPastRequestTime is
	// what the drain limit keeps past request_time to answer such a read and close the connections
	// after it, and defaultDrainLimit is the least drain limit beside request_time's default.
	defaultDrainLimit    = defaultRequestTime + drainPastRequestTime
	drainPastRequestTime = 5 * time.Second
	minDrainLimit        = time.Second
	// answerMinute is the minute after a request's reads end in which its replica publishes its
	// answer or gives it up, the last term of the bound Q + 2S + D + answerMinute on an answer's age.
	answerMinute       = time.Minute
	defaultLandingWait = 10 * time.Second
	minLandingWait     = time.Millisecond
	defaultFollowsRate = 40
	defaultRequestTime = 40 * time.Second
)

// Settings is envoy-catchup's settings table: every setting the program reads, each with its type,
// its default, its rule and when it is required. ReadSettings reads these names and no other, and
// no package of the program reads the environment.
func Settings() []serviceboot.Setting {
	duration := func(minimum time.Duration) string {
		return fmt.Sprintf("Go duration such as 30s, at least %s", minimum)
	}
	return []serviceboot.Setting{
		{Name: NATSURLsSetting, Type: "URL list", Default: "none", RuleText: "nonempty comma-separated NATS server URLs", Required: "always", Description: "the NATS servers of the store account, which every connection dials"},
		{Name: IdentitySetting, Type: "string", Default: "none", RuleText: identityRule, Required: "always", Description: "the catch-up identity the deployed grant of catchup-answer names, whose reply prefix _INBOX_envoy.catchup.<identity> the answering connection takes its answers under; the deployment that first runs catch-up gives it"},
		{Name: NATSTokenFileSetting, Type: "file", Default: "none", RuleText: "readable file holding the projected ServiceAccount token", Required: "always", Description: "the token every connection presents, as the storage or the answering identity's CONNECT user"},
		{Name: HealthPortSetting, Type: "port", Default: strconv.Itoa(defaultHealthPort), RuleText: "decimal port 1 to 65535", Description: "the port of /healthz, /readyz and /metrics"},
		{Name: ContextCapSetting, Type: "integer", Default: "none", RuleText: fmt.Sprintf("whole number from %d to %d", minContextCap, listenerwire.CatchupSlotsMax), Required: "always", Description: "the most contexts one session holds at once"},
		{Name: ReadBoundSetting, Type: "duration", Default: defaultReadBound.String(), RuleText: readBoundRuleText, Description: "D, the longest the reads of one request run before it answers and the library asks again"},
		{Name: MaxQueueAgeSetting, Type: "duration", Default: defaultMaxQueueAge.String(), RuleText: duration(minMaxQueueAge), Description: "Q, the oldest a queued request may be when a replica takes it and still runs it"},
		{Name: ResponseThresholdSetting, Type: "duration", Default: defaultResponseThreshold.String(), RuleText: fmt.Sprintf("%s, at most %s (%s MaxAge), and above %s + 2 × %s + %s + %s", duration(minResponseThreshold), topology.CatchupRequestsMaxAge, topology.CatchupRequestsStream, MaxQueueAgeSetting, contracts.ClockSkewBound, ReadBoundSetting, answerMinute), Description: "R, the response threshold of the session export the store account renders"},
		{Name: PageBytesSetting, Type: "bytes", Default: "the stored-read page budget of one source at ENVOY_NOTIFICATIONS's source limit, read at start", RuleText: "positive whole number of bytes, at least that budget", Description: "the byte bound of one stored-read page"},
		{Name: DrainLimitSetting, Type: "duration", Default: defaultDrainLimit.String(), RuleText: fmt.Sprintf("Go duration such as 45s, at least %s + %s", RequestTimeSetting, drainPastRequestTime), Description: "how long a stop may take to answer the requests in flight"},
		{Name: bus.SenderMessagesPerMinuteEnvVar, Type: "integer", Default: "unset, no limit", RuleText: fmt.Sprintf("whole number from 0 to %d; 0 or blank is no limit", bus.MaxSenderMessagesPerMinute), Description: "the messages each sending session sends a minute"},
		{Name: bus.SenderMessageBurstEnvVar, Type: "integer", Default: "the rate", RuleText: fmt.Sprintf("whole number of at least 1, only beside a rate above 0, that the rate refills in at most %d seconds", bus.MaxSenderRefillTime/time.Second), Description: "the messages each sending session sends at once"},
		{Name: LandingWaitSetting, Type: "duration", Default: defaultLandingWait.String(), RuleText: duration(minLandingWait), Description: "landing_wait, the longest a write waits for a head value's record to land in ENVOY_NOTIFICATIONS before it answers unavailable"},
		{Name: RequestTimeSetting, Type: "duration", Default: defaultRequestTime.String(), RuleText: "at least the stored read's 30s wait bound plus landing_wait, and at most 60s", Description: "request_time, the bound on a context request's head-subject writes, including waits and resends"},
		{Name: DispatchHealthURLSetting, Type: "URL", Default: "unset, which the start check reads as the step off", RuleText: "http or https URL with a nonempty hostname, no user and any port from 1 to 65535", Description: "the /healthz of the stack's Dispatch, whose native_removal.step the start check reads before the replica serves"},
		{Name: FollowsRateSetting, Type: "integer", Default: strconv.Itoa(defaultFollowsRate), RuleText: "whole number of at least 1", Description: "followers page requests per second per replica, and the largest burst"},
	}
}

// Values is the program's settings as ReadSettings took them, each row of Settings at its default
// where the environment leaves it unset.
type Values struct {
	// NATSURLs are the store account's servers, each as nats.go dials it.
	NATSURLs []string
	// Identity is the catch-up identity the deployed grant of catchup-answer names.
	Identity string
	// NATSTokenFile names the file holding the projected token every connection presents.
	NATSTokenFile string
	// HealthPort is the port of /healthz, /readyz and /metrics.
	HealthPort uint16
	// ContextCap is at most listenerwire.CatchupSlotsMax, the cap at which the slot record's largest
	// legal case is asserted.
	ContextCap int
	// ReadBound is D, MaxQueueAge Q and ResponseThreshold R, with Q + 2S + D + 1 minute below R,
	// where S is contracts.ClockSkewBound.
	ReadBound         time.Duration
	MaxQueueAge       time.Duration
	ResponseThreshold time.Duration
	// PageBytes is the byte bound of one stored-read page, or 0 where the setting is unset: Start
	// then takes the page budget of one source at the deployed source limit, which it reads from
	// ENVOY_NOTIFICATIONS.
	PageBytes int64
	// DrainLimit is how long a stop may take.
	DrainLimit time.Duration
	// SenderMessagesPerMinute is each sending session's rate, 0 for no limit, and
	// SenderMessageBurst its burst: 0 with no rate, the rate where the setting is unset.
	SenderMessagesPerMinute int
	SenderMessageBurst      int
	// LandingWait is landing_wait.
	LandingWait time.Duration
	// RequestTime is request_time.
	RequestTime time.Duration
	// DispatchHealthURL is the /healthz address of the stack's Dispatch, "" where the setting is
	// unset, which the start check reads as the step off.
	DispatchHealthURL string
	// FollowsRate is the followers read's page requests a replica admits a second, and its burst.
	FollowsRate int
}

// ReadSettings takes the program's settings from environ, the process environment as os.Environ
// writes it, reading the names Settings lists and no other: a later entry of a name wins over an
// earlier one. A value that does not meet its row's rule, and a required row left unset, is an
// error naming the setting, never a fall back to the default: an operator who wrote a value meant
// it. No error carries a credential.
func ReadSettings(environ []string) (Values, error) {
	listed := map[string]bool{}
	for _, row := range Settings() {
		listed[row.Name] = true
	}
	set := map[string]string{}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if ok && listed[name] {
			set[name] = value
		}
	}
	v := Values{
		HealthPort:        defaultHealthPort,
		ReadBound:         defaultReadBound,
		MaxQueueAge:       defaultMaxQueueAge,
		ResponseThreshold: defaultResponseThreshold,
		DrainLimit:        defaultDrainLimit,
		LandingWait:       defaultLandingWait,
		FollowsRate:       defaultFollowsRate,
		RequestTime:       defaultRequestTime,
	}
	var err error
	if v.NATSURLs, err = readNATSURLs(set); err != nil {
		return Values{}, err
	}
	if v.Identity, err = readIdentity(set); err != nil {
		return Values{}, err
	}
	path, ok := set[NATSTokenFileSetting]
	if !ok {
		return Values{}, fmt.Errorf("%s is required: name the file holding the projected ServiceAccount token", NATSTokenFileSetting)
	}
	if err := checkTokenFile(path); err != nil {
		return Values{}, err
	}
	v.NATSTokenFile = path
	if raw, ok := set[HealthPortSetting]; ok {
		if v.HealthPort, err = serviceboot.ParsePort(HealthPortSetting, raw); err != nil {
			return Values{}, err
		}
	}
	raw, ok := set[ContextCapSetting]
	if !ok {
		return Values{}, fmt.Errorf("%s is required: the most contexts one session holds at once, from %d to %d", ContextCapSetting, minContextCap, listenerwire.CatchupSlotsMax)
	}
	if v.ContextCap, err = readWhole(raw); err != nil || v.ContextCap < minContextCap || v.ContextCap > listenerwire.CatchupSlotsMax {
		return Values{}, fmt.Errorf("invalid %s %q: want a whole number from %d to %d", ContextCapSetting, raw, minContextCap, listenerwire.CatchupSlotsMax)
	}
	if raw, ok := set[FollowsRateSetting]; ok {
		if v.FollowsRate, err = readWhole(raw); err != nil || v.FollowsRate < 1 {
			return Values{}, fmt.Errorf("invalid %s %q: want a whole number of at least 1", FollowsRateSetting, raw)
		}
	}
	if raw, ok := set[ReadBoundSetting]; ok {
		parsed, err := serviceboot.ParseDuration(ReadBoundSetting, raw, time.Second)
		if err != nil || !validReadBound(parsed) {
			return Values{}, fmt.Errorf("invalid %s %q: want %s", ReadBoundSetting, raw, readBoundRuleText)
		}
		v.ReadBound = parsed
	}
	for _, d := range []struct {
		name    string
		minimum time.Duration
		into    *time.Duration
	}{
		{MaxQueueAgeSetting, minMaxQueueAge, &v.MaxQueueAge},
		{ResponseThresholdSetting, minResponseThreshold, &v.ResponseThreshold},
		{DrainLimitSetting, minDrainLimit, &v.DrainLimit},
		{LandingWaitSetting, minLandingWait, &v.LandingWait},
		{RequestTimeSetting, time.Duration(native.StoredReadMaxWaitMs) * time.Millisecond, &v.RequestTime},
	} {
		if raw, ok := set[d.name]; ok {
			if *d.into, err = serviceboot.ParseDuration(d.name, raw, d.minimum); err != nil {
				return Values{}, err
			}
		}
	}
	if raw, ok := set[PageBytesSetting]; ok {
		pageBytes, err := readWhole(raw)
		if err != nil || pageBytes < 1 {
			return Values{}, fmt.Errorf("invalid %s %q: want a positive whole number of bytes", PageBytesSetting, raw)
		}
		v.PageBytes = int64(pageBytes)
	}
	if v.SenderMessagesPerMinute, v.SenderMessageBurst, err = bus.ParseSenderLimit(func(name string) string { return set[name] }); err != nil {
		return Values{}, err
	}
	if raw, ok := set[DispatchHealthURLSetting]; ok {
		if v.DispatchHealthURL, err = readDispatchHealthURL(raw); err != nil {
			return Values{}, err
		}
	}
	if err := v.check(); err != nil {
		return Values{}, err
	}
	return v, nil
}

// check holds v to the rules of Settings that need no file read or network dial: the rows'
// bounds, Q + 2S + D + 1 minute below R, and each sum the program forms of the durations inside
// time.Duration. ReadSettings runs it on what it read, and New on the Values it is given, with a
// test's stored-read wait bound and drain margin in place of the program's where the test sets
// them (checkUnder), so a Values written by hand is held to the table's rules too.
func (v Values) check() error {
	return v.checkUnder(waitBound, drainPastRequestTime)
}

func (v Values) checkUnder(readWait, drainPast time.Duration) error {
	switch {
	case len(v.NATSURLs) == 0:
		return fmt.Errorf("%s names no server", NATSURLsSetting)
	case !validIdentity(v.Identity):
		return fmt.Errorf("invalid %s %q: want %s", IdentitySetting, v.Identity, identityRule)
	case v.NATSTokenFile == "":
		return fmt.Errorf("%s is required", NATSTokenFileSetting)
	case v.HealthPort == 0:
		return fmt.Errorf("invalid %s 0: want a port from 1 to 65535", HealthPortSetting)
	case v.ContextCap < minContextCap:
		return fmt.Errorf("invalid %s %d: want at least %d", ContextCapSetting, v.ContextCap, minContextCap)
	case v.ContextCap > listenerwire.CatchupSlotsMax:
		return fmt.Errorf("invalid %s %d: want at most %d", ContextCapSetting, v.ContextCap, listenerwire.CatchupSlotsMax)
	case v.FollowsRate < 1:
		return fmt.Errorf("invalid %s %d: want at least 1", FollowsRateSetting, v.FollowsRate)
	case v.PageBytes < 0:
		return fmt.Errorf("invalid %s %d: want a positive whole number of bytes", PageBytesSetting, v.PageBytes)
	case v.SenderMessagesPerMinute < 0 || v.SenderMessagesPerMinute > bus.MaxSenderMessagesPerMinute:
		return fmt.Errorf("invalid %s %d: want 0 to %d", bus.SenderMessagesPerMinuteEnvVar, v.SenderMessagesPerMinute, bus.MaxSenderMessagesPerMinute)
	case v.SenderMessagesPerMinute == 0 && v.SenderMessageBurst != 0:
		return fmt.Errorf("%s is %d, but %s sets no limit", bus.SenderMessageBurstEnvVar, v.SenderMessageBurst, bus.SenderMessagesPerMinuteEnvVar)
	case v.SenderMessagesPerMinute > 0 && v.SenderMessageBurst < 1:
		return fmt.Errorf("invalid %s %d: want at least 1", bus.SenderMessageBurstEnvVar, v.SenderMessageBurst)
	}
	if err := senderbudget.CheckBurst(v.SenderMessagesPerMinute, v.SenderMessageBurst); err != nil {
		return err
	}
	if v.DispatchHealthURL != "" {
		if _, err := readDispatchHealthURL(v.DispatchHealthURL); err != nil {
			return err
		}
	}
	if !validReadBound(v.ReadBound) {
		return fmt.Errorf("invalid %s %s: want %s", ReadBoundSetting, v.ReadBound, readBoundRuleText)
	}
	for _, d := range []struct {
		name           string
		value, minimum time.Duration
	}{
		{MaxQueueAgeSetting, v.MaxQueueAge, minMaxQueueAge},
		{ResponseThresholdSetting, v.ResponseThreshold, minResponseThreshold},
		{DrainLimitSetting, v.DrainLimit, minDrainLimit},
		{LandingWaitSetting, v.LandingWait, minLandingWait},
	} {
		if d.value < d.minimum {
			return fmt.Errorf("invalid %s %s: want at least %s", d.name, d.value, d.minimum)
		}
	}
	if v.ResponseThreshold > topology.CatchupRequestsMaxAge {
		return fmt.Errorf("invalid %s %s: want at most %s, the MaxAge of %s", ResponseThresholdSetting, v.ResponseThreshold, topology.CatchupRequestsMaxAge, topology.CatchupRequestsStream)
	}
	// A stored read that waits its whole wait_ms and then sends its read fence, which may wait up to
	// landing_wait, stays inside request_time only where both together fit (readBounds).
	if v.RequestTime > 60*time.Second || readWait+v.LandingWait > v.RequestTime {
		return fmt.Errorf("invalid %s %s: want at least the stored read's %s wait bound plus %s (%s), and at most 60s", RequestTimeSetting, v.RequestTime, readWait, LandingWaitSetting, v.LandingWait)
	}
	if least := v.RequestTime + drainPast; v.DrainLimit < least {
		return fmt.Errorf("invalid %s %s: want at least %s (%s) + %s, %s, so the drain outlasts a stored read admitted before the stop",
			DrainLimitSetting, v.DrainLimit, RequestTimeSetting, v.RequestTime, drainPast, least)
	}
	// The age, from the endpoint's receipt, of the answer to a request a replica runs within these
	// bounds: its wait in the queue, judged on two clocks each within S of the servers', its reads,
	// and the minute in which the answer is published or given up. At R or more the session's
	// import has dropped the reply mapping before such an answer is published.
	age, ok := sumDurations(v.MaxQueueAge, contracts.ClockSkewBound, contracts.ClockSkewBound, v.ReadBound, answerMinute)
	if !ok {
		return fmt.Errorf("%s (%s) + 2 × the clock-skew bound (%s) + %s (%s) + %s passes the longest Go duration, %s: no response threshold is above it",
			MaxQueueAgeSetting, v.MaxQueueAge, contracts.ClockSkewBound, ReadBoundSetting, v.ReadBound, answerMinute, time.Duration(math.MaxInt64))
	}
	if age >= v.ResponseThreshold {
		return fmt.Errorf("%s (%s) + 2 × the clock-skew bound (%s) + %s (%s) + %s is %s, which is not below %s (%s): an answer within those bounds could come after the session export's response threshold",
			MaxQueueAgeSetting, v.MaxQueueAge, contracts.ClockSkewBound, ReadBoundSetting, v.ReadBound, answerMinute, age, ResponseThresholdSetting, v.ResponseThreshold)
	}
	if _, ok := operationBound(v.LandingWait); !ok {
		return fmt.Errorf("invalid %s %s: a context operation's wait, %s beside two landing waits, passes the longest Go duration, %s",
			LandingWaitSetting, v.LandingWait, contextOperationWait, time.Duration(math.MaxInt64))
	}
	return nil
}

// operationBound is the bound of one context operation (operationWait) under landingWait:
// contextOperationWait beside the two landing waits a change can make, of the head it read and of
// its own commit, and false where that sum passes time.Duration's range (sumDurations).
func operationBound(landingWait time.Duration) (time.Duration, bool) {
	return sumDurations(contextOperationWait, landingWait, landingWait)
}

// sumDurations is the sum of terms, and false where a term is negative or the sum passes
// time.Duration's range, where it would wrap and pass every comparison it is held to.
func sumDurations(terms ...time.Duration) (time.Duration, bool) {
	var sum time.Duration
	for _, term := range terms {
		if term < 0 || term > math.MaxInt64-sum {
			return 0, false
		}
		sum += term
	}
	return sum, true
}

// readIdentity reads IdentitySetting from set: required, and of identityRule.
func readIdentity(set map[string]string) (string, error) {
	identity, ok := set[IdentitySetting]
	if !ok {
		return "", fmt.Errorf("%s is required: the catch-up identity the deployed grant of catchup-answer names", IdentitySetting)
	}
	if !validIdentity(identity) {
		return "", fmt.Errorf("invalid %s %q: want %s", IdentitySetting, identity, identityRule)
	}
	return identity, nil
}

// identityRule is the rule of IdentitySetting: an identity the role chain's builders take, which
// build catch-up's reply prefix from it (catchupReplyPrefix).
var identityRule = fmt.Sprintf("one NATS subject token of at most %d bytes: no dot, wildcard or white space", native.RoleChainIdentityMaxBytes)

// validIdentity reports whether identity is of identityRule.
func validIdentity(identity string) bool {
	_, err := catchupReplyPrefix(identity)
	return err == nil
}

// catchupReplyPrefix is the reply prefix of the catch-up identity identity, under which the
// answering connection takes every answer to its own requests.
func catchupReplyPrefix(identity string) (string, error) {
	return native.RoleChainReplyPrefix(native.RoleChainCallerCatchup, identity)
}

// readNATSURLs reads NATSURLsSetting from set: required, and each server URL one nats.go reads as
// written (natsurl.Check) with a NATS scheme, a host and, where it names one, a port from 1 to
// 65535. A refusal names a URL by its position alone, since a URL can carry a credential.
func readNATSURLs(set map[string]string) ([]string, error) {
	raw := set[NATSURLsSetting]
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%s is required: the store account's NATS servers, comma-separated", NATSURLsSetting)
	}
	urls, position, reason := natsurl.Check(strings.Split(raw, ","))
	if reason != "" {
		return nil, fmt.Errorf("%s entry %d: %s", NATSURLsSetting, position, reason)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("%s must name at least one server", NATSURLsSetting)
	}
	for i, server := range urls {
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil || parsed.Hostname() == "" {
			return nil, fmt.Errorf("%s entry %d is not a server URL", NATSURLsSetting, i+1)
		}
		switch parsed.Scheme {
		case "nats", "tls", "ws", "wss":
		default:
			return nil, fmt.Errorf("%s entry %d has no NATS scheme (nats, tls, ws or wss)", NATSURLsSetting, i+1)
		}
		if port := parsed.Port(); port != "" {
			if _, err := serviceboot.ParsePort(NATSURLsSetting, port); err != nil {
				return nil, fmt.Errorf("%s entry %d has a port outside 1 to 65535", NATSURLsSetting, i+1)
			}
		}
	}
	return urls, nil
}

// checkTokenFile refuses path, the value of NATSTokenFileSetting, unless it names a readable file
// holding a token. A refusal names the setting and never the path, which can be where a person
// pasted the token itself, and a file that cannot be read is named by the system's reason alone
// (redact.File).
func checkTokenFile(path string) error {
	if path == "" {
		return fmt.Errorf("%s is set but empty: name the file holding the projected ServiceAccount token", NATSTokenFileSetting)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s names a file that cannot be read: %w", NATSTokenFileSetting, redact.File(err))
	}
	defer clear(contents)
	if len(bytes.TrimSpace(contents)) == 0 {
		return fmt.Errorf("%s names an empty file", NATSTokenFileSetting)
	}
	return nil
}

// errNotWhole is readWhole's refusal of text that is not decimal digits alone.
var errNotWhole = errors.New("not a whole number")

// readWhole reads raw as decimal digits alone, with no sign, space or other character.
func readWhole(raw string) (int, error) {
	if raw == "" || strings.IndexFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, errNotWhole
	}
	return strconv.Atoi(raw)
}

// readDispatchHealthURL reads raw, the value of DispatchHealthURLSetting: an http or https URL with
// a hostname, no user and any port from 1 to 65535, without printing a credential in a refusal.
func readDispatchHealthURL(raw string) (string, error) {
	address, err := url.Parse(raw)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Hostname() == "" || address.User != nil {
		return "", fmt.Errorf("invalid %s: want an http or https URL with a host and no user", DispatchHealthURLSetting)
	}
	if port := address.Port(); port != "" {
		if _, err := serviceboot.ParsePort(DispatchHealthURLSetting, port); err != nil {
			return "", fmt.Errorf("invalid %s: want a port from 1 to 65535", DispatchHealthURLSetting)
		}
	}
	return raw, nil
}
