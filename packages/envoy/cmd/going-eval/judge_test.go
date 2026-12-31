package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going/chips"
	"github.com/sjawhar/envoy/going/eval"
)

func evalFixture(t *testing.T) ([]eval.Task, *eval.Seed, *eval.Labels) {
	t.Helper()
	tasks, seed, labels, err := loadEval()
	if err != nil {
		t.Fatal(err)
	}
	return tasks, seed, labels
}

func labelReader(t *testing.T, seed *eval.Seed, labels *eval.Labels, wrong int) (readAnswer, *int) {
	t.Helper()
	byAnswer := map[string]string{}
	for _, answer := range labels.Answers {
		label := answer.Label
		if wrong > 0 {
			label = eval.LabelPass
			if answer.Label == eval.LabelPass {
				label = eval.LabelFail
			}
			wrong--
		}
		byAnswer[chips.RenderAnswer(answer.Answer, seed)] = label
	}
	if len(byAnswer) != len(labels.Answers) {
		t.Fatalf("%d labelled answers render as %d texts, want each its own", len(labels.Answers), len(byAnswer))
	}
	var mu sync.Mutex
	calls := 0
	read := func(ctx context.Context, words, answer string, facts []string) (judgement, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		label, held := byAnswer[answer]
		if !held {
			return judgement{}, errors.New("the reader was given an answer as no labelled answer renders")
		}
		reading := judgement{Stated: make([]bool, len(facts)), Why: make([]string, len(facts))}
		for i := range reading.Stated {
			reading.Stated[i] = label == eval.LabelPass
		}
		return reading, nil
	}
	return read, &calls
}

func TestTheJudgeAgreesWithTheLabelsWhenItReadsThemAsTheyAreLabelled(t *testing.T) {
	tasks, seed, labels := evalFixture(t)
	read, calls := labelReader(t, seed, labels, 0)
	result := calibrate(t.Context(), read, tasks, seed, labels)
	if result.Error != "" {
		t.Fatalf("the calibration failed: %s", result.Error)
	}
	if result.Answers != eval.JudgeCalibrationAnswers || *calls != eval.JudgeCalibrationAnswers {
		t.Fatalf("read %d answers over %d calls, want %d of each", result.Answers, *calls, eval.JudgeCalibrationAnswers)
	}
	if result.Agreed != result.Answers || !result.meets() {
		t.Fatalf("agreement %d of %d, meets %v, want every answer agreed", result.Agreed, result.Answers, result.meets())
	}
}

func TestTheJudgeMissesItsFloorWhenItDisagreesWithFourOfThirty(t *testing.T) {
	tasks, seed, labels := evalFixture(t)
	for _, row := range []struct {
		wrong int
		meets bool
	}{{3, true}, {4, false}} {
		read, _ := labelReader(t, seed, labels, row.wrong)
		result := calibrate(t.Context(), read, tasks, seed, labels)
		if result.Agreed != eval.JudgeCalibrationAnswers-row.wrong {
			t.Fatalf("with %d answers read against their label, agreement is %d of %d", row.wrong, result.Agreed, result.Answers)
		}
		if result.meets() != row.meets {
			t.Errorf("agreement %d of %d meets the floor: %v, want %v (%s)", result.Agreed, result.Answers, result.meets(), row.meets, result.line())
		}
		if len(result.Disagreed) != row.wrong {
			t.Errorf("the calibration names %d answers it disagreed on, want %d", len(result.Disagreed), row.wrong)
		}
	}
}

func TestACalibrationThatCouldNotReadAnAnswerMeetsNoFloor(t *testing.T) {
	tasks, seed, labels := evalFixture(t)
	agreeing, _ := labelReader(t, seed, labels, 0)
	failing := chips.RenderAnswer(labels.Answers[0].Answer, seed)
	read := func(ctx context.Context, words, answer string, facts []string) (judgement, error) {
		if answer == failing {
			return judgement{}, errors.New("the model answered 503")
		}
		return agreeing(ctx, words, answer, facts)
	}
	result := calibrate(t.Context(), read, tasks, seed, labels)
	if result.Error == "" || result.meets() {
		t.Fatalf("a calibration whose reader failed reports error %q and meets %v, want a failure that meets no floor", result.Error, result.meets())
	}
	if result.Agreed+len(result.Disagreed) >= result.Answers {
		t.Errorf("it counted %d answers of %d, want the failed one left out", result.Agreed+len(result.Disagreed), result.Answers)
	}
}

func TestTheJudgeReadsAnAnswerThroughTheLimiter(t *testing.T) {
	stand := anthropicStandIn(t, func(body []byte) (string, int, int) {
		if !strings.Contains(string(body), "You grade an answer") {
			t.Errorf("the judge's call carries no grading prompt: %s", body)
		}
		return `{"facts":[{"fact":1,"stated":true,"why":"it names DEMO-16"},{"fact":2,"stated":false,"why":"no status"}]}`, 400, 120
	})
	limits := newLimiter(tokenLimit)
	j := &judge{model: standInModel(stand), limits: limits}
	reading, err := j.read(t.Context(), "export times out", "DEMO-16 is the issue.", []string{"DEMO-16 is the issue", "it is in todo"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []bool{true, false}; len(reading.Stated) != 2 || reading.Stated[0] != want[0] || reading.Stated[1] != want[1] {
		t.Fatalf("the judge read %v, want %v", reading.Stated, want)
	}
	if reading.pass() {
		t.Error("a reading with a fact not stated passes, want it to fail")
	}
	if highest, calls := limits.highestMinute(); highest != 520 || calls != 1 {
		t.Fatalf("the limiter counted %d tokens over %d calls, want 520 over 1", highest, calls)
	}
}

func TestTheJudgeRefusesAnAnswerThatReadsNotEveryFact(t *testing.T) {
	for _, row := range []struct {
		name, reply, want string
	}{
		{"no JSON object", "I cannot grade this.", "no JSON object"},
		{"a fact left out", `{"facts":[{"fact":1,"stated":true,"why":"yes"}]}`, "read 1 of the 2 facts"},
		{"a fact with no verdict", `{"facts":[{"fact":1,"stated":true},{"fact":2,"why":"unsure"}]}`, "read 1 of the 2 facts"},
		{"a fact out of range", `{"facts":[{"fact":1,"stated":true},{"fact":5,"stated":true}]}`, "read 1 of the 2 facts"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := parseJudgement(row.reply, 2); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("parseJudgement(%q) = %v, want an error naming %q", row.reply, err, row.want)
			}
		})
	}
	reading, err := parseJudgement("Here it is:\n```json\n"+`{"facts":[{"fact":2,"stated":false,"why":"no"},{"fact":1,"stated":true,"why":"yes"}]}`+"\n```", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !reading.Stated[0] || reading.Stated[1] || reading.Why[1] != "no" {
		t.Fatalf("a reading given out of order came out %v %v", reading.Stated, reading.Why)
	}
}

func TestTheJudgeTriesAgainWhenACallFails(t *testing.T) {
	tries := 0
	stand := anthropicStandIn(t, func([]byte) (string, int, int) {
		tries++
		if tries < 3 {
			return "no object here", 10, 10
		}
		return `{"facts":[{"fact":1,"stated":true,"why":"yes"}]}`, 10, 10
	})
	j := &judge{model: standInModel(stand), limits: newLimiter(tokenLimit)}
	reading, err := j.read(t.Context(), "words", "answer", []string{"one fact"})
	if err != nil || !reading.pass() {
		t.Fatalf("the judge answered %v after %d calls, error %v, want a pass on the third", reading.Stated, tries, err)
	}
	if tries != judgeTries {
		t.Fatalf("the judge made %d calls, want %d", tries, judgeTries)
	}
}

func TestTheJudgesSettingsNameItsModelOrRefuse(t *testing.T) {
	keyFile := writeFile(t, "key", "the-judge-key")
	for _, row := range []struct {
		name     string
		settings map[string]string
		want     string
	}{
		{"the key form", map[string]string{
			judgeEndpointSetting: "http://127.0.0.1:4011", judgeDeploymentSetting: "claude-opus-5-5", judgeKeyFileSetting: keyFile,
		}, ""},
		{"the Azure form", map[string]string{
			judgeEndpointSetting: "https://judge.example/openai/v1", judgeDeploymentSetting: "judge-deployment",
			judgeAPIVersionSetting: "2025-01-01-preview", judgeScopeSetting: "https://judge.example/.default",
			"AZURE_TENANT_ID": "a-tenant", "AZURE_CLIENT_ID": "a-client", "AZURE_FEDERATED_TOKEN_FILE": keyFile,
		}, ""},
		{"no setting at all", map[string]string{}, "the judge's settings are missing: GOING_EVAL_JUDGE_ENDPOINT, GOING_EVAL_JUDGE_DEPLOYMENT"},
		{"the key form without its deployment", map[string]string{
			judgeEndpointSetting: "http://127.0.0.1:4011", judgeKeyFileSetting: keyFile,
		}, "the judge's settings are missing: GOING_EVAL_JUDGE_DEPLOYMENT"},
		{"the key form beside the Azure scope", map[string]string{
			judgeEndpointSetting: "http://127.0.0.1:4011", judgeDeploymentSetting: "claude-opus-5-5", judgeKeyFileSetting: keyFile,
			judgeScopeSetting: "https://judge.example/.default",
		}, "belong to the Azure form"},
		{"the Azure form on http", map[string]string{
			judgeEndpointSetting: "http://judge.example/openai/v1", judgeDeploymentSetting: "judge-deployment",
			"AZURE_TENANT_ID": "a-tenant", "AZURE_CLIENT_ID": "a-client", "AZURE_FEDERATED_TOKEN_FILE": keyFile,
		}, "is no https URL"},
		{"an endpoint that is no URL", map[string]string{
			judgeEndpointSetting: "judge.example", judgeDeploymentSetting: "judge-deployment", judgeKeyFileSetting: keyFile,
		}, "no http or https URL with a host"},
	} {
		t.Run(row.name, func(t *testing.T) {
			model, err := judgeModel(func(name string) string { return row.settings[name] })
			if row.want != "" {
				if err == nil || !strings.Contains(err.Error(), row.want) {
					t.Fatalf("judgeModel() = %v, want an error naming %q", err, row.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if model.ID != row.settings[judgeDeploymentSetting] || model.Endpoint.Token == nil {
				t.Fatalf("the judge's model is %+v, want the deployment of the settings and a token", model)
			}
		})
	}
}
