package main

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/redact"
)

const policyActivationCommand = "policy-activation"

const (
	policyActivationRequestFlag     = "request"
	policyActivationRequestFileFlag = "request-file"
)

const policyActivationForm = policyActivationCommand + " --" + policyActivationRequestFlag + " <request id> | --" + policyActivationRequestFileFlag + " <request file>"

const policyActivationUsage = "broker: usage: broker " + policyActivationForm + ", one of the two, the request file holding the activation request the apply rendered, and nothing else. " +
	"The request of a conversion holds checked_head: the revision and the snapshot_digest that broker " + policyHeadCommand + " prints for the head the conversion's check read"

const policyActivationVersion = 1

type policyActivationReceipt struct {
	IdentityVersion     int                           `json:"identity_version"`
	RequestID           string                        `json:"request_id"`
	Generation          string                        `json:"generation"`
	ProfileFileDigest   string                        `json:"profile_file_digest"`
	ConfigurationDigest string                        `json:"configuration_digest"`
	SnapshotDigest      string                        `json:"snapshot_digest"`
	CheckedHead         policyrev.CheckedHead         `json:"checked_head,omitzero"`
	Revision            string                        `json:"revision"`
	CommittedAt         string                        `json:"committed_at"`
	Apply               policyrev.ActivationApply     `json:"apply"`
	Addresses           []string                      `json:"addresses"`
	Processes           []policyrev.ActivationProcess `json:"processes"`
}

func newPolicyActivationReceipt(receipt policyrev.ActivationReceipt) policyActivationReceipt {
	return policyActivationReceipt{
		IdentityVersion:     policyActivationVersion,
		RequestID:           receipt.Request.ID,
		Generation:          receipt.Request.ProfileGeneration,
		ProfileFileDigest:   receipt.Request.ProfileFileDigest,
		ConfigurationDigest: receipt.Request.ConfigurationDigest,
		SnapshotDigest:      receipt.SnapshotDigest,
		CheckedHead:         receipt.Request.CheckedHead,
		Revision:            strconv.FormatInt(receipt.Revision, 10),
		CommittedAt:         policyTime(receipt.CommittedAt),
		Apply:               receipt.Request.Apply,
		Addresses:           receipt.Request.Addresses,
		Processes:           receipt.Processes,
	}
}

// runPolicyActivation runs policy-activation with args, the words after it.
func runPolicyActivation(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+policyActivationCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, policyActivationUsage) }
	named := flags.String(policyActivationRequestFlag, "", "the request_id of the activation request")
	file := flags.String(policyActivationRequestFileFlag, "", "the activation request file, whose request_id is read")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	id, path := strings.TrimSpace(*named), strings.TrimSpace(*file)
	if flags.NArg() != 0 || flags.NFlag() != 1 || id == "" && path == "" {
		flags.Usage()
		return 2
	}
	var request policyrev.ActivationRequest
	if path != "" {
		var err error
		if request, err = readActivationRequest(path); err != nil {
			fmt.Fprintf(stderr, "%s: --%s %v\n", policyActivationCommand, policyActivationRequestFileFlag, err)
			return 2
		}
		id = request.ID
	}
	cfg, err := config.LoadDatabase(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyActivationCommand, err)
		return 2
	}
	database := "BROKER_DATABASE_URL " + redact.URL(cfg.DatabaseURL)
	st, err := openStore(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", policyActivationCommand, database, err)
		return exitUnknown
	}
	defer st.Close()
	// The head is read before the receipt, so a commit of this very request between the two is answered
	// by its receipt and not as a head that moved.
	var moved error
	if request.CheckedHead != (policyrev.CheckedHead{}) {
		head, err := st.PolicyIdentity(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %s: read the policy head: %v\n", policyActivationCommand, database, err)
			return exitUnknown
		}
		moved = request.CheckedOver(head)
	}
	receipt, found, err := st.ReadPolicyActivation(ctx, id)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: read the receipt of request %s: %v\n", policyActivationCommand, database, id, err)
		return exitUnknown
	}
	if !found {
		fmt.Fprintf(stderr, "%s: %s holds no receipt of request %s: no activation of it has committed\n", policyActivationCommand, database, id)
		if moved != nil {
			fmt.Fprintf(stderr, "%s: no broker will commit request %s: %v\n", policyActivationCommand, id, moved)
		}
		return 1
	}
	line, err := policy.CanonicalJSON(newPolicyActivationReceipt(receipt))
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyActivationCommand, err)
		return exitUnknown
	}
	fmt.Fprintf(stdout, "%s\n", line)
	return 0
}

// checkedHeadMember is the one member that only the request of a conversion holds.
const checkedHeadMember = "checked_head"

var (
	activationRequestMembers = []string{"request_version", "request_id", "generation", "profile_file_digest", "configuration_digest", "addresses", "apply"}
	activationApplyMembers   = []string{"repository", "commit", "workflow_run", "attempt"}
	checkedHeadMembers       = []string{"revision", "snapshot_digest"}
)

func readActivationRequest(path string) (policyrev.ActivationRequest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return policyrev.ActivationRequest{}, fmt.Errorf("%s cannot be read: %s", path, fileerr.Class(err))
	}
	request, err := parseActivationRequest(data)
	if err != nil {
		return policyrev.ActivationRequest{}, fmt.Errorf("%s: %w", path, err)
	}
	return request, nil
}

// parseActivationRequest reads request_version before the other members, since a request of
// another version may hold others.
func parseActivationRequest(data []byte) (policyrev.ActivationRequest, error) {
	none := policyrev.ActivationRequest{}
	object, err := oneObject(data)
	if err != nil {
		return none, err
	}
	var request policyrev.ActivationRequest
	if raw, held := object["request_version"]; held {
		version, ok := policy.VersionMember(raw)
		if !ok {
			return none, errors.New("request_version is not a version, an integer from 1")
		}
		if version != policyrev.ActivationRequestVersion {
			return none, fmt.Errorf("request_version is %d, and this binary reads request_version %d alone", version, policyrev.ActivationRequestVersion)
		}
		request.Version = version
	}
	members := activationRequestMembers
	checked, converts := object[checkedHeadMember]
	if converts {
		members = append(slices.Clone(members), checkedHeadMember)
	}
	if err := exactMembers(object, "", members); err != nil {
		return none, err
	}
	if converts {
		if request.CheckedHead, err = parseCheckedHead(checked); err != nil {
			return none, err
		}
	}
	for _, member := range []struct {
		name  string
		field *string
	}{{"request_id", &request.ID}, {"generation", &request.ProfileGeneration}, {"profile_file_digest", &request.ProfileFileDigest}, {"configuration_digest", &request.ConfigurationDigest}} {
		if err := stringMember(object, "", member.name, member.field); err != nil {
			return none, err
		}
	}
	switch strings.TrimSpace(request.ID) {
	case "":
		return none, errors.New("request_id is empty")
	case request.ID:
	default:
		return none, fmt.Errorf("request_id %q begins or ends with a space", request.ID)
	}
	if generation, err := request.Generation(); err != nil || strconv.FormatInt(generation, 10) != request.ProfileGeneration {
		return none, fmt.Errorf("generation %q is not a decimal whole number above zero, at most 9223372036854775807, with no sign and no leading zero", request.ProfileGeneration)
	}
	if raw := object["addresses"]; raw.Kind() != '[' || jsonv2.Unmarshal(raw, &request.Addresses) != nil {
		return none, errors.New("addresses is not an array of strings")
	}
	if len(request.Addresses) == 0 {
		return none, errors.New("addresses is empty: a request names every address that must hold the candidate")
	}
	for i, serves := range request.Addresses {
		if strings.TrimSpace(serves) == "" {
			return none, errors.New("addresses holds an empty address")
		}
		if slices.Contains(request.Addresses[:i], serves) {
			return none, fmt.Errorf("addresses names %s twice: the two deployments did not render distinct origins", serves)
		}
	}
	apply, err := oneObject(object["apply"])
	if err != nil {
		return none, fmt.Errorf("apply %w", err)
	}
	if err := exactMembers(apply, "apply.", activationApplyMembers); err != nil {
		return none, err
	}
	for _, member := range []struct {
		name  string
		field *string
	}{{"repository", &request.Apply.Repository}, {"commit", &request.Apply.Commit}, {"workflow_run", &request.Apply.WorkflowRun}, {"attempt", &request.Apply.Attempt}} {
		if err := stringMember(apply, "apply.", member.name, member.field); err != nil {
			return none, err
		}
	}
	return request, nil
}

// parseCheckedHead reads the two members of a checked_head as policy-head prints them.
func parseCheckedHead(data []byte) (policyrev.CheckedHead, error) {
	none := policyrev.CheckedHead{}
	object, err := oneObject(data)
	if err != nil {
		return none, fmt.Errorf("%s %w", checkedHeadMember, err)
	}
	within := checkedHeadMember + "."
	if err := exactMembers(object, within, checkedHeadMembers); err != nil {
		return none, err
	}
	var revision, digest string
	if err := stringMember(object, within, "revision", &revision); err != nil {
		return none, err
	}
	if err := stringMember(object, within, "snapshot_digest", &digest); err != nil {
		return none, err
	}
	number, err := strconv.ParseInt(revision, 10, 64)
	if err != nil || number <= 0 || strconv.FormatInt(number, 10) != revision {
		return none, fmt.Errorf("%srevision %q is not a decimal whole number above zero, at most 9223372036854775807, with no sign and no leading zero", within, revision)
	}
	if digest == "" {
		return none, fmt.Errorf("%ssnapshot_digest is empty", within)
	}
	return policyrev.CheckedHead{Revision: number, SnapshotDigest: digest}, nil
}

func oneObject(data []byte) (map[string]jsontext.Value, error) {
	var object map[string]jsontext.Value
	if err := jsonv2.Unmarshal(data, &object); err != nil || object == nil {
		return nil, errors.New("is not one JSON object, each member once")
	}
	return object, nil
}

func exactMembers(object map[string]jsontext.Value, within string, members []string) error {
	for _, name := range slices.Sorted(maps.Keys(object)) {
		if !slices.Contains(members, name) {
			return fmt.Errorf("holds %s%s, which is no member of the activation request", within, name)
		}
	}
	for _, name := range members {
		if _, held := object[name]; !held {
			return fmt.Errorf("has no %s%s, a member of the activation request", within, name)
		}
	}
	return nil
}

func stringMember(object map[string]jsontext.Value, within, name string, field *string) error {
	if raw := object[name]; raw.Kind() != '"' || jsonv2.Unmarshal(raw, field) != nil {
		return fmt.Errorf("%s%s is not a string", within, name)
	}
	return nil
}
