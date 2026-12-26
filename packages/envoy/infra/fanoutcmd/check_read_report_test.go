package fanoutcmd

import (
	"reflect"
	"testing"
)

func TestCheckReadDoneRefusesARunStepAfterAFailedOne(t *testing.T) {
	const target = "p/l/c/ns/fanout"
	reached := clusterAnswered{status: 200, endpoint: true, ca: true}
	refusedCluster := clusterAnswered{status: 403}
	noCA := clusterAnswered{status: 200, endpoint: true}
	noEndpoint := clusterAnswered{status: 200, ca: true}
	read := answered{status: 200}
	denied := answered{status: 403}
	probeForbidden := answered{status: 403, probeForbidden: true}
	cluster := func(ok bool, status int) checkReadStep {
		return checkReadStep{Name: "get_cluster", OK: ok, HTTPStatus: status}
	}
	deployment := func(ok bool, status int) checkReadStep {
		return checkReadStep{Name: "get_deployment", OK: ok, HTTPStatus: status}
	}
	label := func(ok bool) checkReadStep { return checkReadStep{Name: "label", OK: ok} }
	refused := func(ok bool, status int) checkReadStep {
		return checkReadStep{Name: "other_refused", OK: ok, HTTPStatus: status}
	}
	skippedAs := func(name string) checkReadStep { return checkReadStep{Name: name, Skipped: true} }
	unreached := []checkReadStep{skippedAs("get_deployment"), skippedAs("label"), skippedAs("other_refused")}

	for _, c := range []struct {
		name       string
		cluster    clusterOutcome
		deployment stepOutcome
		label      labelOutcome
		refused    stepOutcome
		ok         bool
		steps      []checkReadStep
	}{
		{
			name: "every step passing", cluster: reached, deployment: read, label: checked{true}, refused: probeForbidden, ok: true,
			steps: []checkReadStep{cluster(true, 200), deployment(true, 200), label(true), refused(true, 403)},
		},
		{
			name: "a denied Deployment read", cluster: reached, deployment: denied, label: skipped{}, refused: probeForbidden,
			steps: []checkReadStep{cluster(true, 200), deployment(false, 403), skippedAs("label"), refused(true, 403)},
		},
		{
			name: "a refused cluster read", cluster: refusedCluster, deployment: skipped{}, label: skipped{}, refused: skipped{},
			steps: append([]checkReadStep{cluster(false, 403)}, unreached...),
		},
		{
			name: "a 200 cluster answer with no CA", cluster: noCA, deployment: skipped{}, label: skipped{}, refused: skipped{},
			steps: append([]checkReadStep{cluster(false, 200)}, unreached...),
		},
		{
			name: "a 200 cluster answer with no endpoint", cluster: noEndpoint, deployment: skipped{}, label: skipped{}, refused: skipped{},
			steps: append([]checkReadStep{cluster(false, 200)}, unreached...),
		},
		{
			name: "no cluster answer", cluster: noAnswer{"dial tcp: connection refused"}, deployment: skipped{}, label: skipped{}, refused: skipped{},
			steps: append([]checkReadStep{{Name: "get_cluster", Error: "dial tcp: connection refused"}}, unreached...),
		},
		{
			name: "a 404 for the absent Deployment", cluster: reached, deployment: read, label: checked{true}, refused: answered{status: 404},
			steps: []checkReadStep{cluster(true, 200), deployment(true, 200), label(true), refused(false, 404)},
		},
		{
			name: "a 403 that is no Forbidden Status naming the absent Deployment", cluster: reached, deployment: read, label: checked{true}, refused: denied,
			steps: []checkReadStep{cluster(true, 200), deployment(true, 200), label(true), refused(false, 403)},
		},
		{
			name: "no answer for the absent Deployment", cluster: reached, deployment: read, label: checked{true}, refused: noAnswer{"timeout"},
			steps: []checkReadStep{cluster(true, 200), deployment(true, 200), label(true), {Name: "other_refused", Error: "timeout"}},
		},
		{
			name: "no Deployment answer", cluster: reached, deployment: noAnswer{"timeout"}, label: skipped{}, refused: probeForbidden,
			steps: []checkReadStep{cluster(true, 200), {Name: "get_deployment", Error: "timeout"}, skippedAs("label"), refused(true, 403)},
		},
		{
			name: "an owner without the three names", cluster: reached, deployment: read, label: checked{false}, refused: probeForbidden,
			steps: []checkReadStep{cluster(true, 200), deployment(true, 200), label(false), refused(true, 403)},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			report, err := checkReadDone(target, c.cluster, c.deployment, c.label, c.refused)
			if err != nil {
				t.Fatalf("checkReadDone: %v", err)
			}
			want := checkReadReport{Mode: "check-read", Target: target, OK: c.ok, Steps: c.steps}
			if !reflect.DeepEqual(report, want) {
				t.Errorf("report %+v, want %+v", report, want)
			}
		})
	}

	for _, c := range []struct {
		name       string
		cluster    clusterOutcome
		deployment stepOutcome
		label      labelOutcome
		refused    stepOutcome
	}{
		{"get_deployment run after a refused cluster read", refusedCluster, read, checked{true}, skipped{}},
		{"other_refused run after a refused cluster read", refusedCluster, skipped{}, skipped{}, probeForbidden},
		{"get_deployment run after a 200 with no CA", noCA, read, checked{true}, probeForbidden},
		{"other_refused run after a 200 with no endpoint", noEndpoint, skipped{}, skipped{}, probeForbidden},
		{"a step run after no cluster answer", noAnswer{"timeout"}, noAnswer{"timeout"}, skipped{}, skipped{}},
		{"label checked after a denied Deployment read", reached, denied, checked{false}, probeForbidden},
		{"label checked after no Deployment answer", reached, noAnswer{"timeout"}, checked{true}, probeForbidden},
		{"label checked after get_deployment was skipped", refusedCluster, skipped{}, checked{true}, skipped{}},
		{"get_deployment skipped after a passing cluster read", reached, skipped{}, skipped{}, probeForbidden},
		{"other_refused skipped after a passing cluster read", reached, read, checked{true}, skipped{}},
		{"label skipped after a passing Deployment read", reached, read, skipped{}, probeForbidden},
		{"a missing cluster outcome", nil, skipped{}, skipped{}, skipped{}},
		{"a missing Deployment outcome", reached, nil, skipped{}, probeForbidden},
		{"a missing label outcome", reached, read, nil, probeForbidden},
		{"a missing other_refused outcome", reached, read, checked{true}, nil},
		{"no answer with no text", reached, noAnswer{}, skipped{}, probeForbidden},
		{"an answer with no status", reached, answered{}, skipped{}, probeForbidden},
		{"a Forbidden Status body on a status other than 403", reached, read, checked{true}, answered{status: 404, probeForbidden: true}},
		{"a cluster answer with no status", clusterAnswered{}, skipped{}, skipped{}, skipped{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if report, err := checkReadDone(target, c.cluster, c.deployment, c.label, c.refused); err == nil {
				t.Errorf("checkReadDone built %+v", report)
			}
		})
	}

	t.Run("a refused target", func(t *testing.T) {
		for _, reason := range []refusal{malformedTarget, noCredential} {
			report := checkReadRefused(target, reason)
			want := checkReadReport{Mode: "check-read", Target: target, Error: reason, Steps: []checkReadStep{}}
			if !reflect.DeepEqual(report, want) || report.Steps == nil {
				t.Errorf("report %+v, want %+v", report, want)
			}
		}
	})
}
