package audit

import (
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// The evidence of a judged grant, schema version 1 (R13): the member judge_evidence of the grant's
// request.granted detail (GrantEvidence), the member judge_evidence of each call line and refusal
// line the airlock writes under it (CallEvidence), each broker process's start, mark and stop lines
// (ProcessEvidence), the release's incarnation and values (ReleasedValue, on grant.used), and the
// exporter's horizon line (HorizonLine).
//
// Each field holds one fixed form, which its form tag names and evidenceForms defines: an id, a
// UUID, a decimal, a digest, a policy name, a value of a closed list, a resource in its kind's
// form, an issue key in record.IssueKeyInReason's form, or a status number. The producer fills
// each from the broker's own state, and the readers here (InspectProjectionEvidence for an archive
// row, ReadEvidenceEntries for the broker's log entries) take a member only in its form: a member
// the schema does not hold, a member named twice or in another case, a value outside its form, and
// a string the shared redactor would change (knownShapes) are each an EvidenceFormError, which
// names the record, the member's path and what is wrong, and never a value. So no caller text, no
// person data and no credential reaches what the projector reads.
//
// A field whose json tag says omitempty or omitzero may be absent; every other field is required.
// A name with no target kind has no target fields at all.

// EvidenceVersion is the one schema version of every evidence record: each record's version.
const EvidenceVersion = 1

// The messages of the broker's lines that carry evidence, as its log handler writes them in an
// entry's jsonPayload.message.
const (
	// AirlockCallMessage is the airlock's line for a call to a bound host that it carried or failed
	// (AirlockCall), which carries a CallEvidence under a judged grant.
	AirlockCallMessage = "airlock proxy: a call to a bound host"
	// AirlockRefusalMessage is the line of each refusal the broker writes (answer.RefusalMessage);
	// the airlock's own is the one whose caller_class is AirlockCallerClass, and it carries a
	// CallEvidence under a judged grant.
	AirlockRefusalMessage = "broker: answer refused"
	// AirlockCallerClass is the caller_class of the airlock's refusal line (answer.CallerAirlock).
	AirlockCallerClass = "airlock"
	// EvidenceStartMessage, EvidenceMarkMessage and EvidenceStopMessage are a broker process's
	// start line (seq 0), its mark line each 60 seconds and its stop line at a clean stop, each
	// carrying a ProcessEvidence with the process's last seq.
	EvidenceStartMessage = "airlock proxy: evidence start"
	EvidenceMarkMessage  = "airlock proxy: evidence mark"
	EvidenceStopMessage  = "airlock proxy: evidence stop"
	// PolicyRevisionMessage is the line policy.Current.publish writes for each revision it first
	// publishes, its attribute identity the canonical JSON of the revision's policy.HeadIdentity.
	PolicyRevisionMessage = "broker: policy revision"
	// HorizonMessage is the exporter's line for each generation's drain in a round, whose
	// attributes are a HorizonLine's members.
	HorizonMessage = "audit export: horizon"
)

// PolicyIdentity is the content of policy.HeadIdentity, its six members copied as the broker holds
// them: the revision in force and what identifies it. package audit reads policy's forms
// (policy.ParseHeadIdentity) without importing policy, which links the store.
type PolicyIdentity struct {
	// Revision and ProfileGeneration are bigints as exact decimal strings.
	Revision          string `json:"revision" form:"decimal" source:"broker"`
	SnapshotDigest    string `json:"snapshot_digest" form:"sha256" source:"broker"`
	ProfileGeneration string `json:"profile_generation" form:"decimal" source:"broker"`
	// ProfileFileDigest is the SHA-256 in hex of the profiles file's bytes, "" for a deployment
	// with no file (policy.Profiles.FileDigest).
	ProfileFileDigest   string `json:"profile_file_digest" form:"hex64-or-empty" source:"broker"`
	ConfigurationDigest string `json:"configuration_digest" form:"sha256" source:"broker"`
	DescriptorVersion   int    `json:"descriptor_version" form:"descriptor-version"`
}

// DecidedBy is who decided a name of a judged grant.
type DecidedBy string

const (
	// DecidedByJudge is a name the judge's applied verdict granted.
	DecidedByJudge DecidedBy = "judge"
	// DecidedByPerson is a name the judge handed over and a person granted.
	DecidedByPerson DecidedBy = "person"
	// DecidedByAutomatic is a name the session got at once beside the names that waited.
	DecidedByAutomatic DecidedBy = "automatic"
)

// Delivery is how a granted name's value reaches the session.
type Delivery string

const (
	// DeliveryAirlock is a name whose value the airlock holds.
	DeliveryAirlock Delivery = "airlock"
	// DeliveryReleased is a name whose value Cipher gives the session.
	DeliveryReleased Delivery = "released"
)

// GrantEvidence is the member judge_evidence of a judged grant's request.granted detail, which
// the transaction that commits the grant writes, whoever made its last decision.
type GrantEvidence struct {
	Version   int            `json:"version" form:"version"`
	GrantID   string         `json:"grant_id" form:"uuid" source:"broker"`
	RequestID string         `json:"request_id" form:"uuid" source:"broker"`
	Policy    PolicyIdentity `json:"policy"`
	// ScopeDigest is requests.ScopeDigest, lowercase hex.
	ScopeDigest string `json:"scope_digest" form:"hex64" source:"broker"`
	// IssueKey is the key record.IssueKeyInReason reads from the verdict reason the broker
	// committed, and Model and PromptDigest are what the judge's stored decision names.
	IssueKey     string `json:"issue_key" form:"issue-key" source:"broker"`
	Model        string `json:"model" form:"model" source:"operator"`
	PromptDigest string `json:"prompt_digest" form:"sha256" source:"operator"`
	// Names holds one entry for each name of the grant, each name once.
	Names []NameEvidence `json:"names"`
}

// NameEvidence is one name of a judged grant.
type NameEvidence struct {
	Name      string    `json:"name" form:"policy-name" source:"broker"`
	DecidedBy DecidedBy `json:"decided_by" form:"decided-by" source:"broker"`
	Delivery  Delivery  `json:"delivery" form:"delivery" source:"broker"`
	// Fingerprint is the name's policy.Secret.ProfileDigest, "" for a name served with none.
	Fingerprint string `json:"fingerprint" form:"hex64-or-empty" source:"broker"`
	// TargetKind and TargetResources are the name's target (R12): its kind and each resource of it
	// (TargetResources), both absent for a name with no target kind.
	TargetKind      string          `json:"target_kind,omitempty" form:"target-kind" source:"broker"`
	TargetResources TargetResources `json:"target_resources,omitempty" form:"target-resource" source:"broker"`
}

// CallMethod is a call's method in its closed list: OTHER for every method outside it.
type CallMethod string

// The methods a call record names.
const (
	MethodGet     CallMethod = "GET"
	MethodHead    CallMethod = "HEAD"
	MethodPost    CallMethod = "POST"
	MethodPut     CallMethod = "PUT"
	MethodPatch   CallMethod = "PATCH"
	MethodDelete  CallMethod = "DELETE"
	MethodOptions CallMethod = "OPTIONS"
	MethodOther   CallMethod = "OTHER"
)

// CallOutcome is what became of a call, read from its answer's Cipher-Proxy-Forwarded.
type CallOutcome string

const (
	// OutcomeForwarded: Cipher-Proxy-Forwarded true.
	OutcomeForwarded CallOutcome = "forwarded"
	// OutcomeUnknown: Cipher-Proxy-Forwarded unknown, as after serveBound's cut.
	OutcomeUnknown CallOutcome = "unknown"
	// OutcomeRefused: Cipher-Proxy-Forwarded false, at a refusal's status.
	OutcomeRefused CallOutcome = "refused"
	// OutcomeFailed: Cipher-Proxy-Forwarded false at any other status, as after a failed dial.
	OutcomeFailed CallOutcome = "failed"
	// OutcomeAnswered: the proxy's own answer that is no refusal and carries no
	// Cipher-Proxy-Forwarded, as the 200 of the Azure token exchange.
	OutcomeAnswered CallOutcome = "answered"
)

// AllowRow is the row of a profile's allow that admitted a call, as the profile states it.
type AllowRow struct {
	Method     string `json:"method" form:"allow-method" source:"operator"`
	Host       string `json:"host,omitempty" form:"allow-host" source:"operator"`
	PathPrefix string `json:"pathPrefix" form:"path-prefix" source:"operator"`
}

// CallEvidence is the member judge_evidence of the airlock's call line and refusal line under a
// judged grant, from the server's own facts of the call.
type CallEvidence struct {
	Version int `json:"version" form:"version"`
	// Incarnation is the UUID the broker process made when it started, and Seq the call record's
	// place in its sequence: 1 for its first call record, then the next integer.
	Incarnation string `json:"incarnation" form:"uuid" source:"broker"`
	Seq         int64  `json:"seq" form:"call-seq"`
	GrantID     string `json:"grant_id" form:"uuid" source:"broker"`
	Name        string `json:"name" form:"policy-name" source:"broker"`
	Fingerprint string `json:"fingerprint" form:"hex64-or-empty" source:"broker"`
	// Policy is the identity of the policy that decided the call, and GrantRevision the revision
	// of its grant record's policy.
	Policy        PolicyIdentity `json:"policy"`
	GrantRevision string         `json:"grant_revision" form:"decimal" source:"broker"`
	// TargetKind and TargetResources are the grant's target, as in its grant record; both absent
	// for a name with no target kind.
	TargetKind      string          `json:"target_kind,omitempty" form:"target-kind" source:"broker"`
	TargetResources TargetResources `json:"target_resources,omitempty" form:"target-resource" source:"broker"`
	// ResolvedResource is the resource the kind reads from the path, absent when it names none or
	// two, and for a name with no target kind.
	ResolvedResource string     `json:"resolved_resource,omitempty" form:"target-resource" source:"broker"`
	Method           CallMethod `json:"method" form:"method" source:"broker"`
	Host             string     `json:"host" form:"host" source:"broker"`
	// Allow is the row that admitted the call, absent when no row did.
	Allow *AllowRow `json:"allow,omitempty"`
	// ConfinedRoute is the route of the target's kind that confines the call
	// (ValidConfinedRoute), absent when none does.
	ConfinedRoute string      `json:"confined_route,omitempty" form:"confined-route" source:"broker"`
	Outcome       CallOutcome `json:"outcome" form:"outcome" source:"broker"`
	// Code is the refusal's code, absent for a call that was not refused.
	Code   string `json:"code,omitempty" form:"code" source:"broker"`
	Status int    `json:"status" form:"status"`
	// UpstreamStatus is the status the service answered, absent for a call no service answered.
	UpstreamStatus int `json:"upstream_status,omitempty" form:"status"`
}

// ProcessEvidence is the member judge_evidence of a broker process's start, mark and stop lines:
// the process's incarnation and the seq of its last call record, 0 before its first.
type ProcessEvidence struct {
	Version     int    `json:"version" form:"version"`
	Incarnation string `json:"incarnation" form:"uuid" source:"broker"`
	Seq         int64  `json:"seq" form:"last-seq"`
}

// ReleasedValue is one entry of a release's grant.used values: a released name and the store's id
// of the version whose value the release read, the id the store answered with that value.
type ReleasedValue struct {
	Name         string `json:"name" form:"policy-name" source:"broker"`
	ValueVersion string `json:"value_version" form:"value-version" source:"broker"`
}

// HorizonLine is the exporter's line for one generation's drain in a round (HorizonMessage): the
// generation, the start of the transaction that created it, the cursor its archive is complete
// to, whether it is sealed, and the time every transaction that committed before is at or below
// that cursor. Its times are RFC 3339 UTC with the shortest fraction, as time.RFC3339Nano writes
// a UTC time, and its cursor is the generation's position text (Cursor.Position).
type HorizonLine struct {
	Generation      SourceGeneration `json:"generation" form:"uuid"`
	CreatedAt       time.Time        `json:"created_at" form:"utc-time"`
	Cursor          Cursor           `json:"cursor" form:"cursor"`
	Sealed          bool             `json:"sealed" form:"bool"`
	CompleteThrough time.Time        `json:"complete_through" form:"utc-time"`
}

// TargetResources is a record's target_resources: each resource of the grant's target in its
// kind's canonical lower-case form (ValidTargetResource), sorted and each once, and never empty
// where it is present. A GitHub target gives one owner/name entry for each repository it names,
// and each other kind its one resource. TargetResourcesOf writes it and Holds reads it, so every
// producer writes the member alike and every reader compares a resource with it alike.
type TargetResources []string

// TargetResourcesOf is the target_resources of a target whose resources are resources, as
// proxyrules.Target holds them (a GitHub repository as owner/name in any case, an Azure group as
// its subscription, "/" and its name, a Google project's or a Tailscale device's id): each in
// lower case, sorted and kept once, and nil for none.
func TargetResourcesOf(resources []string) TargetResources {
	if len(resources) == 0 {
		return nil
	}
	canonical := make(TargetResources, len(resources))
	for i, resource := range resources {
		canonical[i] = strings.ToLower(resource)
	}
	slices.Sort(canonical)
	return slices.Compact(canonical)
}

// Holds reports whether resource is one of r's: a call is on its grant's target exactly when its
// resolved_resource is one of the grant's target_resources (R13).
func (r TargetResources) Holds(resource string) bool {
	_, found := slices.BinarySearch(r, resource)
	return found
}

// ValidTargetResource reports whether resource is a resource of kind in the canonical lower-case
// form a target's (record.Target) and a path's (proxyrules' targetResources) are compared in: a
// GitHub repository as owner/name, an Azure resource group as its subscription id, "/" and its
// name, a Google project id, a Tailscale device id. It holds each to record.ParseTarget's rule for
// the location that names it, so a resource is in its form exactly when a request could sign it.
func ValidTargetResource(kind, resource string) bool {
	if resource == "" || len(resource) > maxTargetResource || strings.ToLower(resource) != resource {
		return false
	}
	var target record.Target
	switch kind {
	case record.TargetGitHubRepository:
		owner, name, ok := strings.Cut(resource, "/")
		if !ok {
			return false
		}
		target = record.Target{Account: owner, Repositories: []string{name}}
	case record.TargetAzureResourceGroup:
		subscription, group, ok := strings.Cut(resource, "/")
		if !ok {
			return false
		}
		target.Resource = record.Resource{Kind: kind, Subscription: subscription, Name: group}
	case record.TargetGoogleProject, record.TargetTailscaleDevice:
		target.Resource = record.Resource{Kind: kind, Name: resource}
	default:
		return false
	}
	parsed, err := record.ParseTarget(target.Locations())
	return err == nil && parsed.Equal(target)
}

// maxTargetResource is the longest resource of any kind: a GitHub login of 39 characters, "/" and
// a repository name of 100 (githubname); an Azure group's is 36+1+90, a Google project's 30 and a
// Tailscale device's 64.
const maxTargetResource = 39 + 1 + 100

// confinedRoutes is each target kind's confined routes as proxyrules spells them
// (proxyrules.ConfinedRouteSpellings), read once: the list is proxyrules' own, and its kinds are
// record's, R12's four words, which proxyrules spells alike. A call record's confined_route is one
// of its target kind's.
var confinedRoutes = func() map[string][]string {
	routes := make(map[string][]string, len(record.TargetKinds))
	for _, kind := range record.TargetKinds {
		routes[kind] = proxyrules.ConfinedRouteSpellings(kind)
	}
	return routes
}()

// ValidConfinedRoute reports whether route is one of kind's confined routes, spelled as
// proxyrules.ConfinedRouteSpellings spells them.
func ValidConfinedRoute(kind, route string) bool {
	return slices.Contains(confinedRoutes[kind], route)
}

// The rules a record's members are held to together, beside each member's own form.

func (e GrantEvidence) checkEvidence() string {
	if len(e.Names) == 0 {
		return "no name"
	}
	seen := make(map[string]bool, len(e.Names))
	for _, name := range e.Names {
		if seen[name.Name] {
			return "name repeated"
		}
		seen[name.Name] = true
	}
	return ""
}

func (n NameEvidence) checkEvidence() string {
	return targetFields(n.TargetKind, n.TargetResources, "", "")
}

func (c CallEvidence) checkEvidence() string {
	return targetFields(c.TargetKind, c.TargetResources, c.ResolvedResource, c.ConfinedRoute)
}

// A list of target_resources is never empty, holds at most the entries one target's locations
// hold (record.MaxTargetLocations), and its entries are sorted and each once, so the list is the
// canonical one TargetResourcesOf writes; its kind holds each entry (targetFields).
func (r TargetResources) checkEvidence() string {
	if len(r) == 0 || len(r) > record.MaxTargetLocations {
		return "form"
	}
	for i := 1; i < len(r); i++ {
		if r[i-1] >= r[i] {
			return "form"
		}
	}
	return ""
}

func (h *HorizonLine) checkEvidence() string {
	h.Cursor.Generation = h.Generation
	return ""
}

// targetFields is the rule of a record's target fields: a name with no target kind has none of
// them; one with a kind has its resources, each of that kind, and a resolved resource and a
// confined route of that kind where the call has them.
func targetFields(kind string, resources TargetResources, resolved, route string) string {
	switch {
	case kind == "" && (len(resources) > 0 || resolved != "" || route != ""):
		return "target field with no target kind"
	case kind == "":
		return ""
	case len(resources) == 0:
		return "target kind with no target resource"
	case slices.ContainsFunc(resources, func(resource string) bool { return !ValidTargetResource(kind, resource) }):
		return "target resource outside its kind"
	case resolved != "" && !ValidTargetResource(kind, resolved):
		return "resolved resource outside its kind"
	case route != "" && !ValidConfinedRoute(kind, route):
		return "confined route outside its kind"
	}
	return ""
}

// evidenceForm is one form: the most bytes its decoded text holds, which bounds what a reader
// keeps of a value of it, and read, which sets dst, a field of the form's Go type, from a scalar
// in the form and answers false for any other.
type evidenceForm struct {
	max  int
	read func(dst setter, tok scalarToken) bool
	// wordsOnly is a form that keeps only words of its own list: any other string, a longer one
	// included, it reads as "", which is no failure, and it keeps no text a redactor could change.
	wordsOnly bool
	// unbounded is a form whose producer sets no length: a reader keeps the whole value of a
	// member of it, that member's bytes alone, and max is unused.
	unbounded bool
}

// scalarToken is one JSON scalar: its kind (a string '"', a number '0', 't', 'f' or null 'n')
// and, for a string, its decoded text, for a number the number as written.
type scalarToken struct {
	kind byte
	text string
}

// evidenceForms are the forms a form tag names. TestEveryEvidenceFieldHasAForm holds every field
// of every evidence record to one of them, and each of them to a value it takes and values it
// refuses.
var evidenceForms = map[string]evidenceForm{
	// version is EvidenceVersion as a JSON number, the schema version of the record.
	"version": numberForm(1, func(v int64) bool { return v == EvidenceVersion }),
	// identity-version is a policy revision line's identity_version, policy.HeadIdentityVersion:
	// the one version of the identity this reader holds.
	"identity-version": numberForm(1, func(v int64) bool { return v == 1 }),
	// decimal is a bigint as policy.HeadIdentity writes one: a JSON string of a decimal from 0
	// through 9223372036854775807, with no sign and no leading zero.
	"decimal": textForm(19, func(s string) bool {
		v, ok := canonicalInt64([]byte(s))
		return ok && v >= 0
	}),
	// descriptor-version is descriptor_version: a JSON number from 1 that an int32 holds.
	"descriptor-version": numberForm(10, func(v int64) bool { return v >= 1 && v <= math.MaxInt32 }),
	// uuid is a UUID in the canonical lowercase text PostgreSQL writes (ParseSourceGeneration).
	"uuid": {max: 36, read: readUUID},
	// hex64 is a SHA-256 in lowercase hex, as record.ValidID holds a record id.
	"hex64": textForm(64, record.ValidID),
	// hex64-or-empty is hex64 or "", a fingerprint of a name served with none.
	"hex64-or-empty": textForm(64, func(s string) bool { return s == "" || record.ValidID(s) }),
	// sha256 is "sha256:" and a SHA-256 in lowercase hex, policy.CanonicalDigest's and
	// judge.Digest's one form.
	"sha256": textForm(7+64, func(s string) bool {
		hex, ok := strings.CutPrefix(s, "sha256:")
		return ok && record.ValidID(hex)
	}),
	// issue-key is a Dispatch issue key that record.IssueKeyInReason reads whole: a project key of
	// 2 to 10 characters (contracts.ProjectKeyPattern), a hyphen and the issue's number.
	"issue-key": textForm(10+1+19, validIssueKey),
	// model is the model id a verdict names, as the broker takes one (requests.validVerdict): 1 to
	// 200 characters with no space and no control character.
	"model": textForm(maxModelRunes*utf8.UTFMax, validModel),
	// policy-name is a name the policy serves: an uppercase name (policy's namePattern, which
	// bounds no length; a store bounds it, AWS's and the memory store's at 512 bytes with their
	// prefix) or a dotted one, of at most policy.MaxDottedName characters (policy.ParseDotted).
	"policy-name":  unboundedForm(validPolicyName),
	"decided-by":   closedForm(DecidedByJudge, DecidedByPerson, DecidedByAutomatic),
	"delivery":     closedForm(DeliveryAirlock, DeliveryReleased),
	"target-kind":  closedForm(record.TargetKinds...),
	"method":       closedForm(MethodGet, MethodHead, MethodPost, MethodPut, MethodPatch, MethodDelete, MethodOptions, MethodOther),
	"outcome":      closedForm(OutcomeForwarded, OutcomeUnknown, OutcomeRefused, OutcomeFailed, OutcomeAnswered),
	"call-verdict": closedForm(CallGranted, CallDenied, CallPerson, CallFailed),
	// confined-route is a route of some kind's confinedRoutes; the record's target kind then holds
	// it to that kind's (targetFields).
	"confined-route": closedForm(everyConfinedRoute()...),
	// target-resource is a resource in a lower-case form of some kind, a call's resolved_resource
	// or one entry of a record's target_resources; the record's target kind then holds it to that
	// kind's (targetFields).
	"target-resource": textForm(maxTargetResource, func(s string) bool {
		for _, kind := range record.TargetKinds {
			if ValidTargetResource(kind, s) {
				return true
			}
		}
		return false
	}),
	// host is the bound host a call was for: a lowercase DNS name.
	"host": textForm(253, func(s string) bool { return validHostName(s, false) }),
	// allow-method, allow-host and path-prefix are an allow row's members as the profile states
	// them (proxyrules.Allow), which neither the profiles file's reader nor proxyrules bounds or
	// holds to a grammar; a row admits a call only where they equal the request's (allowOK), so
	// each takes every value a request can match. allow-method is the request's method: an HTTP/1
	// token (net/http's validMethod) or an HTTP/2 :method, which net/http holds to a field value
	// alone (no control character but HTAB; httpguts.ValidHeaderFieldValue).
	"allow-method": unboundedForm(func(s string) bool { return s != "" && !strings.ContainsFunc(s, isControl("\t")) }),
	// allow-host is in any case a host the kind binds (policy's ReasonProfileAllowHost,
	// proxyrules.HostBound, which reads no label under a "*." suffix) and, folded, the CONNECT
	// host it admits, which holds no space or control character.
	"allow-host": unboundedForm(func(s string) bool {
		return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r == ' ' || isControl("")(r) })
	}),
	// path-prefix is any text, "" (every path) among them: prefixOK reads a prefix of the
	// request's decoded path, which holds any byte.
	"path-prefix": unboundedForm(func(string) bool { return true }),
	// code is a refusal's code: an uppercase letter, then uppercase letters, digits and underscores.
	"code": textForm(64, func(s string) bool {
		return s != "" && s[0] >= 'A' && s[0] <= 'Z' && !strings.ContainsFunc(s, func(r rune) bool {
			return (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_'
		})
	}),
	// status is an HTTP status as a JSON number from 100 through 599.
	"status": numberForm(3, func(v int64) bool { return v >= 100 && v <= 599 }),
	// call-seq is a call record's seq, a JSON number from 1; last-seq a process line's, from 0.
	"call-seq": numberForm(19, func(v int64) bool { return v >= 1 }),
	"last-seq": numberForm(19, func(v int64) bool { return v >= 0 }),
	// value-version is a store's id of a value's version: GCP's version number, AWS's VersionId,
	// the memory store's memory-<n>.
	"value-version": textForm(64, func(s string) bool {
		return s != "" && s[0] != '-' && !strings.ContainsFunc(s, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-'
		})
	}),
	// class is a classification's class of an allow row or a permission: none, or a reserved kind
	// of the root's R7; reserved-kind is a reserved operation's kind, a to d.
	"class":         closedForm(append([]string{ClassNone}, reservedKinds...)...),
	"reserved-kind": closedForm(reservedKinds...),
	// link is a classification's link to what a class rests on: 1 to 1,024 bytes of visible
	// ASCII, as long as an identity's text (the capture's buffer); permission is a permission's
	// name, 1 to 200 such bytes.
	"link":       textForm(1024, visibleASCII),
	"permission": textForm(200, visibleASCII),
	// bool is a JSON boolean.
	"bool": {max: 5, read: func(dst setter, tok scalarToken) bool {
		if tok.kind != 't' && tok.kind != 'f' {
			return false
		}
		return dst.setBool(tok.kind == 't')
	}},
	// applied is a request.judged row's applied: false, true or "unknown" (Applied).
	"applied": {max: len(`"unknown"`), read: readApplied},
	// utc-time is an RFC 3339 UTC time with the shortest fraction, as time.RFC3339Nano writes a
	// UTC time.
	"utc-time": {max: 35, read: func(dst setter, tok scalarToken) bool {
		at, ok := canonicalUTC([]byte(tok.text))
		return tok.kind == '"' && ok && dst.setTime(at)
	}},
	// entry-time is a log entry's timestamp as Cloud Logging writes it: RFC 3339 in UTC, any
	// fraction.
	"entry-time": {max: 35, read: func(dst setter, tok scalarToken) bool {
		at, err := time.Parse(time.RFC3339Nano, tok.text)
		return tok.kind == '"' && err == nil && strings.HasSuffix(tok.text, "Z") && dst.setTime(at)
	}},
	// cursor is a generation's position text (ParseCursor); the record's generation completes it.
	"cursor": {max: CursorPositionBytes, read: func(dst setter, tok scalarToken) bool {
		c, err := ParseCursor(SourceGeneration{}, tok.text)
		return tok.kind == '"' && err == nil && dst.setCursor(c)
	}},
	// uuid-or-empty is a line's grant attribute: a UUID, or "" for a call no grant was proved for.
	"uuid-or-empty": {max: 36, read: func(dst setter, tok scalarToken) bool {
		if tok.kind == '"' && tok.text == "" {
			return dst.setString("")
		}
		return readUUID(dst, tok)
	}},
	// airlock-caller is the caller of the airlock's refusal line: "", a grant's id, or a grant's
	// id, "@" and its enrollment's; the grant's id is what it keeps.
	"airlock-caller": {max: 36 + 1 + 36, read: func(dst setter, tok scalarToken) bool {
		grant, enrollment, two := strings.Cut(tok.text, "@")
		switch {
		case tok.kind != '"', two && (grant == "" || !validUUID(enrollment)), grant != "" && !validUUID(grant):
			return false
		}
		return dst.setString(grant)
	}},
	// identity is the attribute of a policy revision line: the canonical JSON of a
	// policy.HeadIdentity, which ReadEvidenceEntries reads by headIdentity's forms.
	"identity": textForm(maxIdentityBytes, utf8.ValidString),
	// line-word is a line's message or caller class, kept only where it is one of the words
	// ReadEvidenceEntries reads, and "" for any other text: an evidence word is short, so a longer
	// text is no such word and is no form failure either.
	"line-word": {max: lineWordBytes, wordsOnly: true, read: func(dst setter, tok scalarToken) bool {
		if tok.kind != '"' {
			return false
		}
		if !lineWords[tok.text] {
			return dst.setString("")
		}
		return dst.setString(tok.text)
	}},
}

// The bounds the forms above take from the broker's own rules.
const (
	// maxModelRunes is requests.validVerdict's bound on a verdict's model.
	maxModelRunes = 200
	// maxDottedName is policy.MaxDottedName, the most characters of a dotted name, whose labels
	// are ASCII; package audit does not import policy, which links the store.
	maxDottedName = 200
	// maxIdentityBytes is room for a policy.HeadIdentity's nine members at their longest.
	maxIdentityBytes = 1024
)

// lineWords are the messages and the caller class ReadEvidenceEntries reads.
var lineWords = map[string]bool{
	AirlockCallMessage: true, AirlockRefusalMessage: true, AirlockCallerClass: true, EvidenceStartMessage: true,
	EvidenceMarkMessage: true, EvidenceStopMessage: true, PolicyRevisionMessage: true, HorizonMessage: true,
}

// lineWordBytes is the longest of lineWords.
var lineWordBytes = func() int {
	longest := 0
	for word := range lineWords {
		longest = max(longest, len(word))
	}
	return longest
}()

// everyConfinedRoute is every confined route of every kind.
func everyConfinedRoute() []string {
	var routes []string
	for _, kind := range record.TargetKinds {
		routes = append(routes, confinedRoutes[kind]...)
	}
	return routes
}

// textForm is a JSON string form of at most max bytes whose text valid holds.
func textForm(max int, valid func(string) bool) evidenceForm {
	return evidenceForm{max: max, read: func(dst setter, tok scalarToken) bool {
		return tok.kind == '"' && len(tok.text) <= max && valid(tok.text) && dst.setString(tok.text)
	}}
}

// unboundedForm is a JSON string form of any length whose text valid holds (evidenceForm's
// unbounded).
func unboundedForm(valid func(string) bool) evidenceForm {
	return evidenceForm{unbounded: true, read: func(dst setter, tok scalarToken) bool {
		return tok.kind == '"' && valid(tok.text) && dst.setString(tok.text)
	}}
}

// isControl reports, for a rune, whether it is an ASCII control character (below a space, or
// DEL) that allowed does not hold.
func isControl(allowed string) func(rune) bool {
	return func(r rune) bool { return (r < ' ' || r == 0x7f) && !strings.ContainsRune(allowed, r) }
}

// closedForm is a JSON string form whose text is one of values.
func closedForm[T ~string](values ...T) evidenceForm {
	longest := 0
	for _, v := range values {
		longest = max(longest, len(v))
	}
	return textForm(longest, func(s string) bool {
		for _, v := range values {
			if string(v) == s {
				return true
			}
		}
		return false
	})
}

// numberForm is a JSON number form of an integer written with no sign, fraction, exponent or
// leading zero, of at most digits digits, that valid holds.
func numberForm(digits int, valid func(int64) bool) evidenceForm {
	return evidenceForm{max: digits, read: func(dst setter, tok scalarToken) bool {
		if tok.kind != '0' || len(tok.text) > digits || strings.HasPrefix(tok.text, "-") {
			return false
		}
		v, ok := canonicalInt64([]byte(tok.text))
		return ok && valid(v) && dst.setInt(v)
	}}
}

func readUUID(dst setter, tok scalarToken) bool {
	generation, err := ParseSourceGeneration(tok.text)
	return tok.kind == '"' && err == nil && dst.setUUID(generation, tok.text)
}

func validUUID(s string) bool {
	_, err := ParseSourceGeneration(s)
	return err == nil
}

func readApplied(dst setter, tok scalarToken) bool {
	switch {
	case tok.kind == 'f':
		return dst.setApplied(AppliedFalse)
	case tok.kind == 't':
		return dst.setApplied(AppliedTrue)
	case tok.kind == '"' && tok.text == "unknown":
		return dst.setApplied(AppliedUnknown)
	}
	return false
}

func validIssueKey(s string) bool {
	project, number, ok := strings.Cut(s, "-")
	return ok && len(project) <= 10 && len(number) <= 19 && record.IssueKeyInReason(s) == s
}

func validModel(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxModelRunes &&
		!strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

// validPolicyName is policy's two forms of a name: an uppercase name (uppercase letters, digits
// and single underscores, starting with a letter; namePattern bounds no length), or a dotted one
// (two or more labels of lowercase letters, digits and single hyphens, each starting with a
// letter and ending in no hyphen, joined by dots, at most policy.MaxDottedName characters).
func validPolicyName(s string) bool {
	if s == "" {
		return false
	}
	if !strings.Contains(s, ".") {
		for i := range len(s) {
			c := s[i]
			switch {
			case c >= 'A' && c <= 'Z':
			case c >= '0' && c <= '9' && i > 0:
			case c == '_' && i > 0 && i < len(s)-1 && s[i-1] != '_':
			default:
				return false
			}
		}
		return true
	}
	if len(s) > maxDottedName {
		return false
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || label[0] < 'a' || label[0] > 'z' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			case c == '-' && label[i-1] != '-':
			default:
				return false
			}
		}
	}
	return true
}

// validHostName is a DNS name: labels of letters, digits and hyphens, none empty and none starting
// or ending with a hyphen, at most 63 each and 253 in all, the last not all digits, which an IPv4
// address's is (proxyrules.HostShapeOK). anyCase takes uppercase letters as well.
func validHostName(s string, anyCase bool) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
			case anyCase && c >= 'A' && c <= 'Z':
			default:
				return false
			}
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

// visibleASCII is a non-empty text of visible ASCII alone: no space and no control character.
func visibleASCII(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}
