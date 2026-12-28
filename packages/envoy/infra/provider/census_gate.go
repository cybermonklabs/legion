package provider

import (
	"context"
	"fmt"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/property"

	"github.com/cybermonklabs/legion/packages/envoy/infra/census"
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
	return infer.CheckResponse[GateInputs]{Inputs: inputs, Failures: gateCheckFailures(request.NewInputs)}, nil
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
	value := func(value property.Value) census.GateValue {
		text := ""
		if value.IsString() {
			text = value.AsString()
		}
		return census.GateValue{Text: text, Given: !value.IsNull(), Unknown: value.IsComputed()}
	}
	list := func(field property.Value) census.GateList {
		if field.IsComputed() {
			return census.GateList{Unknown: true}
		}
		var items []census.GateValue
		if field.IsArray() {
			for _, item := range field.AsArray().All {
				items = append(items, value(item))
			}
		}
		return census.GateList{Items: items}
	}
	fields := census.GateFields{
		Source: value(inputs.Get("source")), DropKinds: list(inputs.Get("dropKinds")), DropUsers: list(inputs.Get("dropUsers")),
		CensusOutput: value(inputs.Get("censusOutput")),
		RunID:        value(inputs.Get("runId")), Attempt: value(inputs.Get("attempt")), Commit: value(inputs.Get("commit")),
	}
	live := inputs.Get("live")
	fields.Live = census.GateLive{Given: !live.IsNull(), Unknown: live.IsComputed()}
	if live.IsMap() {
		object := live.AsMap()
		fields.Live.Kubeconfig, fields.Live.HubNamespace = value(object.Get("kubeconfig")), value(object.Get("hubNamespace"))
		fields.Live.CensusNamespace, fields.Live.StatefulSetName = value(object.Get("censusNamespace")), value(object.Get("statefulSetName"))
		fields.Live.BrokerURL, fields.Live.CredentialsFile = value(object.Get("brokerUrl")), value(object.Get("credentialsFile"))
		fields.Live.ReaderServiceAccount, fields.Live.BrokerAudience = value(object.Get("readerServiceAccount")), value(object.Get("brokerAudience"))
	}
	if refusal := census.GateInputRefusal(fields, false); refusal != nil {
		return []p.CheckFailure{{Property: refusal.Field, Reason: refusal.Message}}
	}
	return nil
}

func acceptGate(ctx context.Context, inputs GateInputs) error {
	known := func(text string) census.GateValue { return census.GateValue{Text: text, Given: text != ""} }
	list := func(identities []string) census.GateList {
		items := make([]census.GateValue, len(identities))
		for index, identity := range identities {
			items[index] = known(identity)
		}
		return census.GateList{Items: items}
	}
	fields := census.GateFields{
		Source: known(inputs.Source), DropKinds: list(inputs.DropKinds), DropUsers: list(inputs.DropUsers),
		CensusOutput: known(inputs.CensusOutput), RunID: known(inputs.RunID), Attempt: known(inputs.Attempt), Commit: known(inputs.Commit),
	}
	if live := inputs.Live; live != nil {
		fields.Live = census.GateLive{
			Given: true, Kubeconfig: known(live.Kubeconfig), HubNamespace: known(live.HubNamespace), CensusNamespace: known(live.CensusNamespace),
			StatefulSetName: known(live.StatefulSetName), BrokerURL: known(live.BrokerURL), CredentialsFile: known(live.CredentialsFile),
			ReaderServiceAccount: known(live.ReaderServiceAccount), BrokerAudience: known(live.BrokerAudience),
		}
	}
	if refusal := census.GateInputRefusal(fields, true); refusal != nil {
		return fmt.Errorf("%s: %s", census.ReasonInvalidInput, refusal.Message)
	}
	if inputs.Source == census.GateSourceOutput {
		provenance := census.Provenance{RunID: inputs.RunID, Attempt: inputs.Attempt, Commit: inputs.Commit}
		return gateRefusal(census.JudgeOutput(inputs.CensusOutput, provenance, inputs.DropKinds, inputs.DropUsers))
	}
	live := inputs.Live
	credential, err := census.GoogleReader(live.CredentialsFile, live.ReaderServiceAccount, live.BrokerAudience)
	if err != nil {
		return fmt.Errorf("%s: census reader: %w", census.ReasonInvalidInput, err)
	}
	result, err := census.Start(ctx, census.Request{
		Kubeconfig: live.Kubeconfig, HubNamespace: live.HubNamespace, CensusNamespace: live.CensusNamespace,
		StatefulSetName: live.StatefulSetName, BrokerURL: live.BrokerURL, Credential: credential,
		DropKinds: inputs.DropKinds, DropUsers: inputs.DropUsers,
	})
	if err != nil {
		return fmt.Errorf("%s: census read: %w", census.ReasonReadFailed, err)
	}
	return gateRefusal(census.JudgeResult(result, inputs.DropKinds, inputs.DropUsers))
}

func gateRefusal(reason *census.Reason) error {
	if reason == nil {
		return nil
	}
	return fmt.Errorf("%s: %s", reason.Code, reason.Message)
}
