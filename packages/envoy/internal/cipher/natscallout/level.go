package natscallout

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

type loginRule struct {
	name, setting string
	on            func(Settings) bool
}

var loginRules []loginRule

type answerableLevel struct {
	level int
	rules []loginRule
}

func answerableLevels() []answerableLevel {
	return answerable(natslevel.Records(), natslevel.Record{Denies: natsgrant.LevelDenies(natsgrant.LevelExample())}, loginRules)
}

func answerable(records []natslevel.Record, code natslevel.Record, rules []loginRule) []answerableLevel {
	for _, rule := range rules {
		code.Rules = append(code.Rules, natslevel.Rule{Name: rule.name})
	}
	levels := []answerableLevel{{level: 0}}
	for _, record := range records {
		if natslevel.MayOffer(code, record) != nil {
			continue
		}
		var needed []loginRule
		for _, rule := range rules {
			if slices.ContainsFunc(record.Rules, func(kept natslevel.Rule) bool { return kept.Name == rule.name }) {
				needed = append(needed, rule)
			}
		}
		levels = append(levels, answerableLevel{level: record.Level, rules: needed})
	}
	return levels
}

// OfferedLevels are the levels that a login service with settings answers at, ascending: each one
// this build can answer at whose rules settings turn on.
func OfferedLevels(settings Settings) []int { return offered(answerableLevels(), settings) }

func offered(levels []answerableLevel, settings Settings) []int {
	var on []int
	for _, level := range levels {
		if !slices.ContainsFunc(level.rules, func(rule loginRule) bool { return !rule.on(settings) }) {
			on = append(on, level.level)
		}
	}
	return on
}

// LoginLevelsLabelName is the image label that says at which login levels the image can answer.
const LoginLevelsLabelName = "org.cybermonklabs.envoy.login-levels"

// LoginLevelsLabel is that label's value: each level that this build can answer at, with the settings
// that turn it on.
func LoginLevelsLabel() (string, error) { return levelsLabel(answerableLevels()) }

func levelsLabel(levels []answerableLevel) (string, error) {
	type labelled struct {
		Level    int               `json:"level"`
		Settings map[string]string `json:"settings"`
	}
	label := struct {
		Levels []labelled `json:"levels"`
	}{Levels: make([]labelled, len(levels))}
	for index, level := range levels {
		settings := make(map[string]string, len(level.rules))
		for _, rule := range level.rules {
			settings[rule.setting] = "true"
		}
		label.Levels[index] = labelled{Level: level.level, Settings: settings}
	}
	text, err := json.Marshal(label)
	return string(text), err
}

func loginName(keys []loginKeys, levels []int) string {
	shown := make([]string, len(keys))
	for i, set := range keys {
		shown[i] = set.shown()
	}
	return natslevel.OfferName(connectionName+" keys="+strings.Join(shown, ","), slices.Min(levels), slices.Max(levels))
}
