package natscallout

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

func TestLoginLevelRecordOffersALevelWithItsSettings(t *testing.T) {
	t.Parallel()
	kept := natslevel.Deny{Subject: "a.>"}
	records := []natslevel.Record{
		{Level: 1, Denies: []natslevel.Deny{kept}},
		{Level: 2, Denies: []natslevel.Deny{kept}, Rules: []natslevel.Rule{{Name: "hold"}}},
	}
	rules := []loginRule{{name: "hold", setting: "BROKER_HOLD", on: func(s Settings) bool { return s.Account == "held" }}}

	for _, row := range []struct {
		name     string
		code     natslevel.Record
		rules    []loginRule
		settings Settings
		want     []int
		label    string
	}{
		{"the setting on", natslevel.Record{Denies: []natslevel.Deny{kept}}, rules, Settings{Account: "held"}, []int{0, 1, 2},
			`{"levels":[{"level":0,"settings":{}},{"level":1,"settings":{}},{"level":2,"settings":{"BROKER_HOLD":"true"}}]}`},
		{"the setting off", natslevel.Record{Denies: []natslevel.Deny{kept}}, rules, Settings{}, []int{0, 1},
			`{"levels":[{"level":0,"settings":{}},{"level":1,"settings":{}},{"level":2,"settings":{"BROKER_HOLD":"true"}}]}`},
		{"a build without the rule", natslevel.Record{Denies: []natslevel.Deny{kept}}, nil, Settings{Account: "held"}, []int{0, 1},
			`{"levels":[{"level":0,"settings":{}},{"level":1,"settings":{}}]}`},
		{"a build without the deny", natslevel.Record{}, rules, Settings{Account: "held"}, []int{0}, `{"levels":[{"level":0,"settings":{}}]}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			levels := answerable(records, row.code, row.rules)
			require.Equal(t, row.want, offered(levels, row.settings))
			label, err := levelsLabel(levels)
			require.NoError(t, err)
			require.Equal(t, row.label, label)
		})
	}
}

func TestThisBuildKeepsTheBucketsRuleWithoutASetting(t *testing.T) {
	t.Parallel()
	levels := answerableLevels()
	newest := levels[len(levels)-1]
	require.Equal(t, natslevel.Newest(), newest.level, "this build keeps each deny and rule of the newest record")
	require.Empty(t, newest.rules, "no setting turns the newest level on")
	offered := OfferedLevels(Settings{})
	require.Equal(t, natslevel.Newest(), offered[len(offered)-1])

	first, ok := natslevel.FirstRule(natslevel.RuleBucketsReleasedOnly)
	require.True(t, ok)
	unkept := answerable(natslevel.Records(), natslevel.Record{Denies: natsgrant.LevelDenies(natsgrant.LevelExample())}, nil)
	require.Equal(t, first-1, unkept[len(unkept)-1].level, "a build that does not keep %s answers below level %d", natslevel.RuleBucketsReleasedOnly, first)
}

func TestLoginLevelRecordLabel(t *testing.T) {
	t.Parallel()
	dockerfile, err := os.ReadFile("../../../docker/Dockerfile")
	require.NoError(t, err)
	written, err := lastStageLabel(string(dockerfile))
	require.NoError(t, err)
	offered, err := LoginLevelsLabel()
	require.NoError(t, err)
	var image, code map[string]any
	require.NoError(t, json.Unmarshal([]byte(written), &image))
	require.NoError(t, json.Unmarshal([]byte(offered), &code))
	require.Equal(t, code, image, "the levels in the Dockerfile's label, beside those that the login service offers")

	label := "LABEL " + LoginLevelsLabelName + "='{}'\n"
	for name, text := range map[string]string{
		"no label":                    "FROM a\n",
		"a label of an earlier stage": "FROM a AS build\n" + label + "FROM b\n",
		"two labels":                  "FROM a\n" + label + label,
	} {
		_, err := lastStageLabel(text)
		require.Error(t, err, name)
	}
}

var loginLevelsLine = regexp.MustCompile(`(?m)^LABEL ` + regexp.QuoteMeta(LoginLevelsLabelName) + `='([^']*)'$`)

func lastStageLabel(dockerfile string) (string, error) {
	stage := dockerfile[strings.LastIndex("\n"+dockerfile, "\nFROM "):]
	found := loginLevelsLine.FindAllStringSubmatch(stage, -1)
	if len(found) != 1 {
		return "", errors.New("the last stage of the Dockerfile has not exactly one line of the label " + LoginLevelsLabelName)
	}
	return found[0][1], nil
}
