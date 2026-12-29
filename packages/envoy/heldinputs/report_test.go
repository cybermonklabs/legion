package heldinputs

import (
	"reflect"
	"strings"
	"testing"
)

func reportData() map[string]string {
	return map[string]string{
		"schema-version": "1", "stack": "staging", "source-commit": strings.Repeat("a", 40),
		"topology-release": "59.4.0", "deploy-id": "123:2", "step": "none",
		"daemon-consumer": `[]`, "daemon-consumer-live": `[]`,
		"hub-services": `["client","routes","login","cipher"]`,
		"auth-floor":   strings.Repeat("b", 40), "session-max-age": "3h",
	}
}

func TestReportValidatesEveryDeclaredValueAndIgnoresOnlyTopLevelMetadata(t *testing.T) {
	data := reportData()
	data["undeclared-secret"] = "MUST-NOT-APPEAR"
	report, err := ParseReport(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(report.IgnoredKeys(), []string{"undeclared-secret"}) {
		t.Fatal(report.IgnoredKeys())
	}
	inputs, err := report.Project(StreamsSessionAge)
	if err != nil {
		t.Fatal(err)
	}
	if inputs.SessionMaxAge != "3h" {
		t.Fatal(inputs)
	}
	if _, ok := inputs.Values["undeclared-secret"]; ok {
		t.Fatal("metadata became executable")
	}
	data["session-max-age"] = "6h"
	if raw, present := report.Value("session-max-age"); !present || raw != "3h" {
		t.Fatal(raw, present)
	}
	for key, value := range map[string]string{
		"notifications-allow-msg-ttl": "true", "auth-floor": "bad", "session-max-age": "bad-age",
		"hub-services": `["client","client"]`, "daemon-consumer-live": `null`,
		"auth-observations": `{"schemaVersion":1,"schemaVersion":1}`,
	} {
		t.Run(key, func(t *testing.T) {
			bad := reportData()
			bad[key] = value
			if _, err := ParseReport(bad); err == nil || strings.Contains(err.Error(), value) && value == "MUST-NOT-APPEAR" {
				t.Fatal(err)
			}
		})
	}
	for _, raw := range []string{"", "  "} {
		t.Run("empty-desired-age-"+raw, func(t *testing.T) {
			data := reportData()
			data["session-max-age"] = raw
			if _, err := ParseReport(data); err == nil {
				t.Fatal("empty desired session-max-age accepted")
			}
		})
	}
}

func TestReportMissingInputsFailClosedAndReleaseComparisonIsNumeric(t *testing.T) {
	for _, key := range []string{"schema-version", "source-commit", "step", "daemon-consumer", "daemon-consumer-live", "hub-services"} {
		t.Run(key, func(t *testing.T) {
			data := reportData()
			delete(data, key)
			if _, err := ParseReport(data); err == nil {
				t.Fatal("accepted missing", key)
			}
		})
	}
	data := reportData()
	data["hub-services"] = `[]`
	if _, err := ParseReport(data); err == nil {
		t.Fatal("empty inventory accepted")
	}
	report, err := ParseReport(reportData())
	if err != nil {
		t.Fatal(err)
	}
	if err := report.CheckTarget("prod", "60.0.0"); err == nil {
		t.Fatal("wrong stack accepted")
	}
	if err := report.CheckTarget("staging", "59.3.99"); err == nil {
		t.Fatal("newer topology accepted")
	}
	if err := report.CheckTarget("staging", "59.10.0"); err != nil {
		t.Fatal(err)
	}
	data = reportData()
	delete(data, "session-max-age")
	report, err = ParseReport(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, present := report.Value("session-max-age"); present {
		t.Fatal("absence replaced")
	}
	if _, err := report.Project(StreamsSessionAge); err == nil {
		t.Fatal("missing operation input accepted")
	}
	if _, err := report.Project(StreamsUpdate); err != nil {
		t.Fatal("plain streams update required lane inputs", err)
	}
	if _, err := report.Project(StreamsUpdateLanes); err == nil {
		t.Fatal("streams update --lanes accepted missing ENVOY_NATIVE_SENDS/lanes")
	}
	data = reportData()
	data["lanes"] = "notice"
	report, err = ParseReport(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := report.Project(StreamsUpdateLanes); err == nil {
		t.Fatal("streams update --lanes accepted missing ENVOY_NATIVE_SENDS")
	}
	data["ENVOY_NATIVE_SENDS"] = "dispatch/envoy-native-sends"
	report, err = ParseReport(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := report.Project(StreamsUpdateLanes); err != nil {
		t.Fatal(err)
	}
}
