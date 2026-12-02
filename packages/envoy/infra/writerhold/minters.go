package writerhold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// The accepted list (§3a, "Who can mint the operator's token"): the ConfigMap
// envoy-operator-accepted-minters in namespace envoy-operator, which the deployment's
// cluster-grants/ renders, under one data key, AcceptedMintersKey, whose value is a JSON array of
// AcceptedMinter, each entry accepted by an answer to plan F's item 8(d) or 8(f)
// (AcceptedMinter.Answer). An empty array accepts no finding.
const (
	AcceptedMintersNamespace = "envoy-operator"
	AcceptedMintersConfigMap = "envoy-operator-accepted-minters"
	AcceptedMintersKey       = "accepted.json"
)

// minterReportAge bounds the report's age: it says who could mint the operator's token or write the
// hold's tables when it ran, so the preflight takes one run less than an hour before (§3a).
const minterReportAge = time.Hour

// MinterFinding is one holder the minter script reports (#4679), as it writes it: a principal,
// Right, the script's sentence naming the permissions and where they come from, Role, the role it
// holds on Resource, that role's Permissions that mint the operator's token or write the hold's
// tables, and GrantedAt, the resource the binding is made on (a project, a cluster, a namespace).
// A person never appears in the report (#4679), so no finding names one, and no accepted entry
// does either.
type MinterFinding struct {
	Principal   string   `json:"principal"`
	Right       string   `json:"right"`
	Role        string   `json:"role"`
	Resource    string   `json:"resource"`
	Permissions []string `json:"permissions"`
	GrantedAt   string   `json:"granted_at"`
}

// MinterUnknown is one step the minter script could not read, and why.
type MinterUnknown struct {
	Step   string `json:"step"`
	Reason string `json:"reason"`
}

// minterReport is the report operator-token-minters.sh --report writes (plan E line 2148,
// its findings structured by #4679, its credits and residuals by #5297; its own test harness
// writes scripts/testdata/operator-token-minters-report.json): {"run_at": "<RFC 3339>",
// "findings": [{"principal", "right", "role", "resource", "permissions", "granted_at"}],
// "credited": [{"principal", "right", "resource", "granted_at", "policy", "declared", "live"}],
// "residuals": [{"principal", "right", "resource", "granted_at", "residual", "tracked_by"}],
// "unknown": [{"step", "reason"}], "allowances": [{"flag", "value"}]}. The lists are pointers so
// that a report missing one is told from a report whose list is empty. The auditor's entrypoint
// adds `renders` to the script's report, [{"object", "commit", "run_id", "generation"}].
type minterReport struct {
	RunAt      *time.Time         `json:"run_at"`
	Findings   *[]MinterFinding   `json:"findings"`
	Credited   *[]MinterCredit    `json:"credited"`
	Residuals  *[]MinterResidual  `json:"residuals"`
	Unknown    *[]MinterUnknown   `json:"unknown"`
	Allowances *[]MinterAllowance `json:"allowances"`
	Renders    *[]MinterRender    `json:"renders"`
}

// MinterAllowance is one allowance the minter run was given, as the script writes it: the flag
// (--service-agent, --rbac-only-member or --fleet) and its value. Each lets a principal or a
// reading pass, so the hold prints each one and `hold set` records it; none refuses the hold, since
// an allowance is the operator's deliberate choice.
type MinterAllowance struct {
	Flag  string `json:"flag"`
	Value string `json:"value"`
}

// String is the allowance as the run was given it: "<flag> <value>".
func (a MinterAllowance) String() string { return a.Flag + " " + a.Value }

// MinterCredit is one grant the minter script credits rather than reports (#5297, its CREDIT
// line): a grant whose use on the broker's pods the broker's pod fence refuses, its Principal and
// Right as that line prints them, Resource and GrantedAt as a finding's, the fence's Policy that
// refuses the use, and the fence's digests, Declared in the renders and Live in the cluster. The
// script's run exits 0 with credits ("a CREDIT or ALLOWANCE line is neither" a finding nor an
// UNKNOWN), so the hold prints each and decides nothing on it.
type MinterCredit struct {
	Principal string `json:"principal"`
	Right     string `json:"right"`
	Resource  string `json:"resource"`
	GrantedAt string `json:"granted_at"`
	Policy    string `json:"policy"`
	Declared  string `json:"declared"`
	Live      string `json:"live"`
}

// MinterResidual is one credited grant's use the broker's pod fence does not refuse (#5297, its
// ALLOWANCE line): the grant, as a credit names it, the Residual's text and the issue it is
// TrackedBy. The script's own text for one reads that "the hold's preflight reads the hold's
// writers apart from this check", and its run exits 0 with one, so the hold prints each and
// decides nothing on it.
type MinterResidual struct {
	Principal string `json:"principal"`
	Right     string `json:"right"`
	Resource  string `json:"resource"`
	GrantedAt string `json:"granted_at"`
	Residual  string `json:"residual"`
	TrackedBy string `json:"tracked_by"`
}

// MinterRender is one render object the auditor's entrypoint fetched and gave the check
// (cybermonklabs/legion#5667, operator-token-minters/entrypoint.sh): the Object's name in the
// renders' bucket, the Commit and the RunID of the CI run that wrote it, and the object's
// Generation it read. It says which code the run read, so the hold prints and records each, and
// decides nothing on it.
type MinterRender struct {
	Object     string `json:"object"`
	Commit     string `json:"commit"`
	RunID      string `json:"run_id"`
	Generation string `json:"generation"`
}

// String is the render as `hold set`'s done entry records it.
func (r MinterRender) String() string {
	return fmt.Sprintf("%s at generation %s, commit %s, run %s", r.Object, r.Generation, r.Commit, r.RunID)
}

// MinterReading is what the preflight's minter check read beside its decision: the allowances the
// run was given and the renders it read, which `hold set` records, and the grants the script
// credited and their residuals. The caller prints each (printMinterReading), and none refuses the
// hold.
type MinterReading struct {
	Allowances []MinterAllowance
	Credited   []MinterCredit
	Residuals  []MinterResidual
	Renders    []MinterRender
}

// AcceptedMinter is one entry of the accepted list, as the deployment's cluster-grants/ renders it:
// a principal, its Right (the role a finding names for it), the clause of plan F's go-live items
// it falls under (8(d) for a minter, 8(f) for a hold writer), and the link to the answer that
// accepts it, each required; and two optional fields. Cluster, when set, names the one cluster the
// entry accepts its principal on, as the minter report names a cluster in a finding's resource
// after "cluster:" (the operator's cluster by its bare name, every other as
// <project>/<location>/<name>); only such an entry may take Right "*", every right there. Reason is
// text for its reader alone, which changes no match. No entry names a person, because the report
// never does.
type AcceptedMinter struct {
	Principal string  `json:"principal"`
	Right     string  `json:"right"`
	Clause    string  `json:"clause"`
	Answer    string  `json:"answer"`
	Cluster   *string `json:"cluster,omitempty"`
	Reason    *string `json:"reason,omitempty"`
}

// everyRight is an accepted entry's Right that accepts any role, on its cluster alone.
const everyRight = "*"

// accepts reports whether a accepts f: f's principal is a's, f's role is a's right, or a's right is
// every right, and, when a names a cluster, f's resource is exactly "cluster:" and that cluster. A
// reason changes nothing here.
func (a AcceptedMinter) accepts(f MinterFinding) bool {
	if a.Principal != f.Principal || (a.Right != everyRight && a.Right != f.Role) {
		return false
	}
	return a.Cluster == nil || f.Resource == "cluster:"+*a.Cluster
}

// PreflightMinters is the preflight's minter check (§3a, "How the preflight reads it"): it runs the
// minter auditor as the Job job, the --minters-job of `hold prepare` or `hold set`, on op.Auditor
// (runMinterAuditor), and checks the report its run pod's log ends with, beside the check's exit
// code, against the accepted list, read through op.Hub.Client (checkMinterReport). No job is a
// refusal naming it. It returns what the report holds beside its decision, which its caller prints,
// and records the allowances and the renders of.
func PreflightMinters(ctx context.Context, op *Operator, job string, now func() time.Time) (MinterReading, error) {
	if job == "" {
		return MinterReading{}, refusef(StepPreflight, "no minter report: the hold takes --minters-job <name>, the Job it creates from CronJob %s/%s to run the minter auditor, whose log is the report", mintersAuditorNamespace, mintersAuditorCronJob)
	}
	data, source, exit, err := runMinterAuditor(ctx, op.Auditor, op.wait, job)
	if err != nil {
		return MinterReading{}, err
	}
	return checkMinterReport(ctx, op.Hub.Client, source, data, exit, now)
}

// checkMinterReport checks data, the report source names, which the check that wrote it ended
// with exit, and the accepted list through client (the get on that one ConfigMap the deployment
// grants the operator). The check exits 0 with no finding and no unknown step and 1 with a finding
// (operator-token-minters.sh), so a report that does not say what its exit says, a finding or an
// unknown step after 0 or no finding after 1, is UNKNOWN naming both. It stops the hold unless the
// report ran under one hour before now, its unknown list is empty, and every finding, the hold
// writers included, has an accepted entry that accepts it (AcceptedMinter.accepts); a finding with
// none is named by its principal, role and resource. A person never appears in the report, so no
// accepted entry names one. A report or a list that does not read whole is UNKNOWN, and so is a
// report whose unknown list names a step. It returns the report's allowances, credits, residuals
// and renders, none of which refuses anything.
func checkMinterReport(ctx context.Context, client kubernetes.Interface, source string, data []byte, exit int32, now func() time.Time) (MinterReading, error) {
	runAt, findings, unknown, reading, err := readMinterReport(source, data)
	if err != nil {
		return MinterReading{}, err
	}
	if (exit == 0 && len(findings)+len(unknown) > 0) || (exit == 1 && len(findings) == 0) {
		return MinterReading{}, unknownf(StepPreflight, nil, "the minter report %s holds %d findings and %d unknown steps, and its check exited %d, where the check exits 0 with neither and 1 with a finding", source, len(findings), len(unknown), exit)
	}
	at := now()
	if age := at.Sub(runAt); age < 0 || age >= minterReportAge {
		return MinterReading{}, refusef(StepPreflight, "the minter report %s ran at %s, %s before now (%s); the hold takes a report under %s old", source, runAt.Format(time.RFC3339), age.Round(time.Second), at.UTC().Format(time.RFC3339), minterReportAge)
	}
	if len(unknown) > 0 {
		steps := make([]string, len(unknown))
		for i, u := range unknown {
			steps[i] = fmt.Sprintf("%s (%s)", u.Step, u.Reason)
		}
		return MinterReading{}, unknownf(StepPreflight, nil, "the minter report %s could not read: %s", source, strings.Join(steps, "; "))
	}
	accepted, err := readAcceptedMinters(ctx, client)
	if err != nil {
		return MinterReading{}, err
	}
	var refused []string
	for _, f := range findings {
		if !slices.ContainsFunc(accepted, func(a AcceptedMinter) bool { return a.accepts(f) }) {
			refused = append(refused, fmt.Sprintf("%q (role %q on %q)", f.Principal, f.Role, f.Resource))
		}
	}
	if len(refused) > 0 {
		return MinterReading{}, refusef(StepPreflight, "the minter report %s names holders that %s/%s does not accept: %s", source, AcceptedMintersNamespace, AcceptedMintersConfigMap, strings.Join(refused, ", "))
	}
	return reading, nil
}

// printMinterReading prints, for the operator, on stderr, so a command's stdout holds its own
// answer alone (`hold prepare`'s hold id), each allowance the minter run was given, each grant it
// credited to the broker's pod fence, each residual it named and each render it read.
func printMinterReading(stderr io.Writer, r MinterReading) {
	for _, a := range r.Allowances {
		fmt.Fprintf(stderr, "the minter report's run was given %q\n", a.String())
	}
	for _, c := range r.Credited {
		fmt.Fprintf(stderr, "the minter report credits %q's %q on %q (%q) to the broker's pod fence: %q refuses its use on the broker's pods (declared %q; live %q)\n",
			c.Principal, c.Right, c.Resource, c.GrantedAt, c.Policy, c.Declared, c.Live)
	}
	for _, res := range r.Residuals {
		fmt.Fprintf(stderr, "the minter report's residual of %q's %q on %q (%q): %q (tracked by %q)\n",
			res.Principal, res.Right, res.Resource, res.GrantedAt, res.Residual, res.TrackedBy)
	}
	for _, render := range r.Renders {
		fmt.Fprintf(stderr, "the minter report's run read the render %q\n", render.String())
	}
}

// minterOutputs are the allowances and the renders of r as `hold set`'s done entry records them:
// minters_allowance.<i>, "<flag> <value>", and minters_render.<i>, "<object> at generation <g>,
// commit <c>, run <r>".
func minterOutputs(r MinterReading) map[string]string {
	out := map[string]string{}
	for i, a := range r.Allowances {
		out[fmt.Sprintf("minters_allowance.%d", i)] = a.String()
	}
	for i, render := range r.Renders {
		out[fmt.Sprintf("minters_render.%d", i)] = render.String()
	}
	return out
}

// readMinterReport reads data, the report source names, strictly: one JSON object with run_at,
// findings, credited, residuals, unknown, allowances and renders, no other field, each entry the
// fields the script and its entrypoint write and no other. A finding that leaves out or empties any
// of the structured five (a permissions list with no entry, or an empty one) is UNKNOWN, naming its
// index and each field it lacks, so a report in the sentence form alone, a principal and a right,
// is UNKNOWN; so is an allowance that lacks its flag or its value, a credit, a residual or a render
// that lacks any of its fields, and anything else that does not read, naming the report.
func readMinterReport(source string, data []byte) (time.Time, []MinterFinding, []MinterUnknown, MinterReading, error) {
	fail := func(format string, args ...any) (time.Time, []MinterFinding, []MinterUnknown, MinterReading, error) {
		return time.Time{}, nil, nil, MinterReading{}, unknownf(StepPreflight, nil, "the minter report %s"+format, append([]any{source}, args...)...)
	}
	var report minterReport
	if err := decodeStrict(data, &report); err != nil {
		return time.Time{}, nil, nil, MinterReading{}, unknownf(StepPreflight, err, "decode the minter report %s", source)
	}
	switch {
	case report.RunAt == nil:
		return fail(" has no run_at")
	case report.Findings == nil || report.Unknown == nil || report.Allowances == nil:
		return fail(" lacks its findings, its unknown list or its allowances")
	case report.Credited == nil || report.Residuals == nil:
		return fail(" lacks its credited list or its residuals")
	case report.Renders == nil:
		return fail(" lacks its renders")
	}
	for i, a := range *report.Allowances {
		if lacks := emptyFields("flag", a.Flag, "value", a.Value); lacks != "" {
			return fail("'s allowances[%d] lacks its %s", i, lacks)
		}
	}
	for i, f := range *report.Findings {
		var lacks []string
		for _, field := range []struct {
			name  string
			empty bool
		}{
			{"principal", f.Principal == ""}, {"role", f.Role == ""}, {"resource", f.Resource == ""},
			{"permissions", len(f.Permissions) == 0 || slices.Contains(f.Permissions, "")},
			{"granted_at", f.GrantedAt == ""},
		} {
			if field.empty {
				lacks = append(lacks, field.name)
			}
		}
		if len(lacks) > 0 {
			return fail("'s findings[%d] lacks its %s", i, joinLacks(lacks))
		}
	}
	for i, c := range *report.Credited {
		if lacks := emptyFields("principal", c.Principal, "right", c.Right, "resource", c.Resource, "granted_at", c.GrantedAt,
			"policy", c.Policy, "declared", c.Declared, "live", c.Live); lacks != "" {
			return fail("'s credited[%d] lacks its %s", i, lacks)
		}
	}
	for i, r := range *report.Residuals {
		if lacks := emptyFields("principal", r.Principal, "right", r.Right, "resource", r.Resource, "granted_at", r.GrantedAt,
			"residual", r.Residual, "tracked_by", r.TrackedBy); lacks != "" {
			return fail("'s residuals[%d] lacks its %s", i, lacks)
		}
	}
	for i, r := range *report.Renders {
		if lacks := emptyFields("object", r.Object, "commit", r.Commit, "run_id", r.RunID, "generation", r.Generation); lacks != "" {
			return fail("'s renders[%d] lacks its %s", i, lacks)
		}
	}
	return *report.RunAt, *report.Findings, *report.Unknown,
		MinterReading{Allowances: *report.Allowances, Credited: *report.Credited, Residuals: *report.Residuals, Renders: *report.Renders}, nil
}

// emptyFields names, as joinLacks does, each field of pairs (a name, then its value) whose value is
// empty.
func emptyFields(pairs ...string) string {
	return joinLacks(emptyNames(pairs...))
}

// emptyNames are the names of pairs (a name, then its value) whose value is empty, in order.
func emptyNames(pairs ...string) []string {
	var lacks []string
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			lacks = append(lacks, pairs[i])
		}
	}
	return lacks
}

// readAcceptedMinters reads the accepted list: the ConfigMap's AcceptedMintersKey, a JSON array of
// entries each with a principal, a right, a clause and an answer, and optionally a cluster and a
// reason, as text (AcceptedMinter). A ConfigMap that cannot be read, a missing key, a value that is
// not a list, and an entry that does not read (a field of another type, or one the entry does not
// take), leaves out or empties a field it has, or takes every right with no cluster, are UNKNOWN,
// naming the entry's place in the list and what is wrong with it.
func readAcceptedMinters(ctx context.Context, client kubernetes.Interface) ([]AcceptedMinter, error) {
	where := AcceptedMintersNamespace + "/" + AcceptedMintersConfigMap
	cm, err := client.CoreV1().ConfigMaps(AcceptedMintersNamespace).Get(ctx, AcceptedMintersConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, unknownf(StepPreflight, err, "read ConfigMap %s", where)
	}
	text, ok := cm.Data[AcceptedMintersKey]
	if !ok {
		return nil, unknownf(StepPreflight, nil, "ConfigMap %s holds no %s", where, AcceptedMintersKey)
	}
	var entries []json.RawMessage
	if err := decodeStrict([]byte(text), &entries); err != nil {
		return nil, unknownf(StepPreflight, err, "decode ConfigMap %s's %s", where, AcceptedMintersKey)
	}
	if entries == nil {
		return nil, unknownf(StepPreflight, nil, "ConfigMap %s's %s is not a list", where, AcceptedMintersKey)
	}
	accepted := make([]AcceptedMinter, len(entries))
	for i, raw := range entries {
		a := &accepted[i]
		if err := decodeStrict(raw, a); err != nil {
			return nil, unknownf(StepPreflight, err, "ConfigMap %s's %s entry %d does not read", where, AcceptedMintersKey, i)
		}
		if lacks := entryLacks(*a); lacks != "" {
			return nil, unknownf(StepPreflight, nil, "ConfigMap %s's %s entry %d lacks its %s", where, AcceptedMintersKey, i, lacks)
		}
		if a.Right == everyRight && a.Cluster == nil {
			return nil, unknownf(StepPreflight, nil, "ConfigMap %s's %s entry %d takes right %q, every right, with no cluster, where it is taken only on a cluster", where, AcceptedMintersKey, i, everyRight)
		}
	}
	return accepted, nil
}

// entryLacks names the fields of a that are empty, in the entry's order ("clause", "principal,
// right, clause and answer"), or "" for a whole entry. A required field left out of the JSON decodes
// empty, so it is named the same way; an optional one, cluster or reason, is named only when it is
// there and empty.
func entryLacks(a AcceptedMinter) string {
	lacks := emptyNames("principal", a.Principal, "right", a.Right, "clause", a.Clause, "answer", a.Answer)
	for _, f := range []struct {
		name  string
		value *string
	}{{"cluster", a.Cluster}, {"reason", a.Reason}} {
		if f.value != nil && *f.value == "" {
			lacks = append(lacks, f.name)
		}
	}
	return joinLacks(lacks)
}

// joinLacks is fields as a finding names what an entry lacks: "clause", or "principal, right,
// clause and answer"; "" for none.
func joinLacks(fields []string) string {
	if len(fields) < 2 {
		return strings.Join(fields, "")
	}
	return strings.Join(fields[:len(fields)-1], ", ") + " and " + fields[len(fields)-1]
}

// decodeStrict decodes data, one JSON value, into into, refusing an unknown field and anything
// after the value.
func decodeStrict(data []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more than one JSON value")
	}
	return nil
}
