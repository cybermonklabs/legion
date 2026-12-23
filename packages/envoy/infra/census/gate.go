package census

import (
	"context"
	"errors"
	"fmt"
	"strings"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
)

type CensusLive struct {
	Kubeconfig           string `pulumi:"kubeconfig" provider:"secret"`
	HubNamespace         string `pulumi:"hubNamespace"`
	CensusNamespace      string `pulumi:"censusNamespace"`
	StatefulSetName      string `pulumi:"statefulSetName"`
	BrokerURL            string `pulumi:"brokerUrl"`
	CredentialsFile      string `pulumi:"credentialsFile"`
	ReaderServiceAccount string `pulumi:"readerServiceAccount"`
	BrokerAudience       string `pulumi:"brokerAudience"`
}

func (*CensusLive) Annotate(annotation infer.Annotator) {
	annotation.SetToken("index", "CensusLive")
}

type GateInputs struct {
	Source       string      `pulumi:"source"`
	DropKinds    []string    `pulumi:"dropKinds,optional"`
	DropUsers    []string    `pulumi:"dropUsers,optional"`
	Live         *CensusLive `pulumi:"live,optional"`
	CensusOutput string      `pulumi:"censusOutput,optional"`
	RunID        string      `pulumi:"runId,optional"`
	Attempt      string      `pulumi:"attempt,optional"`
	Commit       string      `pulumi:"commit,optional"`
}

type GateState struct {
	Source    string      `pulumi:"source"`
	DropKinds []string    `pulumi:"dropKinds,optional"`
	DropUsers []string    `pulumi:"dropUsers,optional"`
	Live      *CensusLive `pulumi:"live,optional"`
	RunID     string      `pulumi:"runId,optional"`
	Attempt   string      `pulumi:"attempt,optional"`
	Commit    string      `pulumi:"commit,optional"`
}

type Gate struct{}

func (*Gate) Annotate(annotation infer.Annotator) {
	annotation.SetToken("index", "CensusGate")
}

func (*Gate) Check(ctx context.Context, request infer.CheckRequest) (infer.CheckResponse[GateInputs], error) {
	inputs, failures, err := infer.DefaultCheck[GateInputs](ctx, request.NewInputs)
	if err != nil || len(failures) != 0 {
		return infer.CheckResponse[GateInputs]{Inputs: inputs, Failures: failures}, err
	}
	failures = gateCheckFailures(request.NewInputs)
	return infer.CheckResponse[GateInputs]{Inputs: inputs, Failures: failures}, nil
}

func (*Gate) Diff(context.Context, infer.DiffRequest[GateInputs, GateState]) (infer.DiffResponse, error) {
	return infer.DiffResponse{HasChanges: true}, nil
}

func (*Gate) Create(ctx context.Context, request infer.CreateRequest[GateInputs]) (infer.CreateResponse[GateState], error) {
	state := gateState(request.Inputs)
	if !request.DryRun {
		if err := acceptGate(ctx, request.Inputs); err != nil {
			return infer.CreateResponse[GateState]{}, err
		}
	}
	return infer.CreateResponse[GateState]{ID: request.Name, Output: state}, nil
}

func (*Gate) Update(ctx context.Context, request infer.UpdateRequest[GateInputs, GateState]) (infer.UpdateResponse[GateState], error) {
	state := gateState(request.Inputs)
	if !request.DryRun {
		if err := acceptGate(ctx, request.Inputs); err != nil {
			return infer.UpdateResponse[GateState]{}, err
		}
	}
	return infer.UpdateResponse[GateState]{Output: state}, nil
}

func gateState(inputs GateInputs) GateState {
	return GateState{
		Source: inputs.Source, DropKinds: inputs.DropKinds, DropUsers: inputs.DropUsers, Live: inputs.Live,
		RunID: inputs.RunID, Attempt: inputs.Attempt, Commit: inputs.Commit,
	}
}

func gateCheckFailures(inputs property.Map) []p.CheckFailure {
	failure := func(field, message string) []p.CheckFailure {
		return []p.CheckFailure{{Property: field, Reason: message}}
	}
	source := inputs.Get("source")
	if source.IsComputed() {
		return nil
	}
	if !source.IsString() || source.AsString() != "live" && source.AsString() != "output" {
		return failure("source", "source must be live or output")
	}
	hasDrop := false
	for _, field := range []string{"dropKinds", "dropUsers"} {
		value := inputs.Get(field)
		if value.IsComputed() {
			hasDrop = true
			continue
		}
		if !value.IsArray() {
			continue
		}
		for _, item := range value.AsArray().All {
			if item.IsComputed() {
				hasDrop = true
				continue
			}
			if !item.IsString() || strings.TrimSpace(item.AsString()) == "" {
				return failure(field, field+" must contain nonempty identities")
			}
			hasDrop = true
		}
	}
	if !hasDrop {
		return failure("dropKinds", "dropKinds or dropUsers must name at least one identity")
	}
	if source.AsString() == "live" {
		for _, field := range []string{"censusOutput", "runId", "attempt", "commit"} {
			if value, present := inputs.GetOk(field); present && !value.IsNull() {
				return failure(field, field+" belongs only to source=output")
			}
		}
		live := inputs.Get("live")
		if live.IsComputed() {
			return nil
		}
		if !live.IsMap() {
			return failure("live", "source=live requires live")
		}
		for _, field := range []string{"kubeconfig", "hubNamespace", "censusNamespace", "statefulSetName", "brokerUrl", "credentialsFile", "readerServiceAccount", "brokerAudience"} {
			value := live.AsMap().Get(field)
			if !value.IsComputed() && (!value.IsString() || strings.TrimSpace(value.AsString()) == "") {
				return failure("live."+field, "live."+field+" is required")
			}
		}
		return nil
	}
	if live, present := inputs.GetOk("live"); present && !live.IsNull() {
		return failure("live", "live belongs only to source=live")
	}
	for _, field := range []string{"runId", "attempt", "commit"} {
		value := inputs.Get(field)
		if value.IsComputed() || value.IsNull() || value.IsString() && value.AsString() == "" {
			continue
		}
		if !value.IsString() || !provenanceFieldValid(field, value.AsString()) {
			return failure(field, provenanceFieldMessage(field))
		}
	}
	return nil
}

func acceptGate(ctx context.Context, inputs GateInputs) error {
	if inputs.Source != "live" && inputs.Source != "output" {
		return errors.New("invalid_input: source must be live or output")
	}
	if len(inputs.DropKinds) == 0 && len(inputs.DropUsers) == 0 {
		return errors.New("invalid_input: dropKinds or dropUsers must name at least one identity")
	}
	for _, list := range [][]string{inputs.DropKinds, inputs.DropUsers} {
		for _, identity := range list {
			if strings.TrimSpace(identity) == "" {
				return errors.New("invalid_input: drop identities must be nonempty")
			}
		}
	}
	var result Result
	if inputs.Source == "live" {
		if inputs.Live == nil {
			return errors.New("invalid_input: source=live requires live")
		}
		if inputs.CensusOutput != "" || inputs.RunID != "" || inputs.Attempt != "" || inputs.Commit != "" {
			return errors.New("invalid_input: source=live refuses output fields")
		}
		live := inputs.Live
		credential, err := GoogleReader(live.CredentialsFile, live.ReaderServiceAccount, live.BrokerAudience)
		if err != nil {
			return fmt.Errorf("invalid_input: census reader: %w", err)
		}
		result, err = Start(ctx, Request{
			Kubeconfig: live.Kubeconfig, HubNamespace: live.HubNamespace, CensusNamespace: live.CensusNamespace,
			StatefulSetName: live.StatefulSetName, BrokerURL: live.BrokerURL, Credential: credential,
			DropKinds: inputs.DropKinds, DropUsers: inputs.DropUsers,
		})
		if err != nil {
			return fmt.Errorf("read_failed: census read: %w", err)
		}
	} else {
		if inputs.Live != nil {
			return errors.New("invalid_input: source=output refuses live")
		}
		for _, field := range []struct{ name, value string }{{"runId", inputs.RunID}, {"attempt", inputs.Attempt}, {"commit", inputs.Commit}} {
			if !provenanceFieldValid(field.name, field.value) {
				return fmt.Errorf("invalid_input: %s", provenanceFieldMessage(field.name))
			}
		}
		if inputs.CensusOutput == "" {
			return errors.New("census_output: censusOutput is required for source=output")
		}
		provenance, decoded, err := DecodeEnvelope(inputs.CensusOutput)
		if err != nil {
			return fmt.Errorf("census_output: censusOutput is not a valid census envelope: %w", err)
		}
		for _, field := range []struct{ name, actual, expected string }{
			{"runId", provenance.RunID, inputs.RunID}, {"attempt", provenance.Attempt, inputs.Attempt}, {"commit", provenance.Commit, inputs.Commit},
		} {
			if field.actual != field.expected {
				return fmt.Errorf("census_output: censusOutput %s does not match this update", field.name)
			}
		}
		result = decoded
	}
	if err := result.Validate(); err != nil {
		return fmt.Errorf("census_output: census returned an invalid result: %w", err)
	}
	if result.NoReading != nil {
		return fmt.Errorf("%s: %s", result.NoReading.Code, result.NoReading.Message)
	}
	if reason := Evaluate(*result.Reading, inputs.DropKinds, inputs.DropUsers); reason != nil {
		return fmt.Errorf("%s: %s", reason.Code, reason.Message)
	}
	return nil
}

func provenanceFieldValid(field, value string) bool {
	if value == "" {
		return false
	}
	if field == "commit" {
		if len(value) != 40 {
			return false
		}
		for index := range len(value) {
			if value[index] < '0' || value[index] > '9' && value[index] < 'a' || value[index] > 'f' {
				return false
			}
		}
		return true
	}
	positive := false
	for index := range len(value) {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
		positive = positive || value[index] != '0'
	}
	return field != "attempt" || positive
}

func provenanceFieldMessage(field string) string {
	switch field {
	case "commit":
		return "commit must be a full 40-character lowercase hexadecimal commit"
	case "attempt":
		return "attempt must be positive decimal text"
	default:
		return "runId must be decimal text"
	}
}
