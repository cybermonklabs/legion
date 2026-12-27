package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// gaugeSource is the file every wrong decoder replaces, from the checkout root.
const gaugeSource = "packages/envoy/internal/dispatch/dbgauge/cloudsql.go"

// substitution is one checked replacement of a wrong decoder: old must occur exactly once.
type substitution struct{ old, new string }

// wrongDecoder is one of cf-gauge's wrong decoders: its substitutions, the dbgauge test that must
// fail on it, and a phrase that test's failure must print, so a failure for another reason (a
// build that does not compile, a fixture missing) is never counted as the decoder's rejection.
type wrongDecoder struct {
	name          string
	substitutions []substitution
	test          string
	phrase        string
}

// wrongDecoders are the six wrong decoders Verification's cf-gauge names.
var wrongDecoders = []wrongDecoder{
	{
		name: "utilization-percent",
		substitutions: []substitution{{
			"Sample{End: u.At, Utilization: u.Value, ReservedCores: reservedCores}",
			"Sample{End: u.At, Utilization: u.Value / 100, ReservedCores: reservedCores}",
		}},
		test:   "TestTheCloudSQLGaugeDecodesTheRefusingCapture",
		phrase: "decision differs: the decoded reading is admitted, the hand-read one refused by load",
	},
	{
		name:          "oldest-point",
		substitutions: []substitution{{"return points[len(points)-1].Value, nil", "return points[0].Value, nil"}},
		test:          "TestTheCloudSQLGaugeDecodesTheAdmittingCapture",
		phrase:        "FreeBytes = ",
	},
	{
		name:          "first-page-only",
		substitutions: []substitution{{`if answer.NextPageToken == "" {`, `if answer.NextPageToken == "" || page == 1 {`}},
		test:          "TestASecondPageOfOneSeriesIsRead",
		phrase:        "was never asked for",
	},
	{
		name: "tier-cores",
		substitutions: []substitution{{
			"if reservedCores, ok := reservedAt[u.At]; ok {",
			"if _, ok := reservedAt[u.At]; ok { reservedCores := cores;",
		}},
		test:   "TestReservedCoresComeFromEachSample",
		phrase: "decision differs: the decoded reading is admitted, the hand-read one refused by load",
	},
	{
		name: "swap-used-quota",
		substitutions: []substitution{
			{"used, err := g.newest(ctx, client, token, rec, diskUsedMetric, diskStart, end)", "used, err := g.newest(ctx, client, token, rec, diskQuotaMetric, diskStart, end)"},
			{"quota, err := g.newest(ctx, client, token, rec, diskQuotaMetric, diskStart, end)", "quota, err := g.newest(ctx, client, token, rec, diskUsedMetric, diskStart, end)"},
		},
		test:   "TestTheCloudSQLGaugeDecodesTheAdmittingCapture",
		phrase: "decision differs: the decoded reading is refused by disk, the hand-read one admitted",
	},
	{
		// Free disk from the configured disk size alone: on the admitting capture, whose quota
		// (850.31 GiB) is below the 864 GiB its settings name after a resize, it decodes 13.69 GiB
		// more free disk than the quota leaves. The quota stays in the expression so the source
		// still compiles with it read.
		name: "settings-size-alone",
		substitutions: []substitution{{
			"provisioned, err := Provisioned(int64(math.Round(quota)), settingsBytes)",
			"provisioned, err := Provisioned(int64(math.Round(quota))*0+settingsBytes, settingsBytes)",
		}},
		test:   "TestFreeDiskUsesTheSmallerOfQuotaAndSettings",
		phrase: "want the quota",
	},
}

// mutantIdentity is one wrong decoder's row of identities.json.
type mutantIdentity struct {
	SourceSHA256 string `json:"source_sha256"`
	Overlay      string `json:"overlay"`
	Test         string `json:"test"`
	Phrase       string `json:"phrase"`
}

// writeMutants writes each wrong decoder's source and overlay into its own directory under
// output, and identities.json. Every substitution is checked before the first directory is made,
// and an existing directory is refused rather than overwritten.
func writeMutants(root, output string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return err
	}
	source := filepath.Join(root, gaugeSource)
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	sources := make([]string, len(wrongDecoders))
	for i, decoder := range wrongDecoders {
		text := string(data)
		for _, s := range decoder.substitutions {
			if strings.Count(text, s.old) != 1 {
				return fmt.Errorf("%s: %s holds %d sites of %q, want exactly one", decoder.name, gaugeSource, strings.Count(text, s.old), s.old)
			}
			text = strings.Replace(text, s.old, s.new, 1)
		}
		sources[i] = text
	}
	if err := os.MkdirAll(output, 0o700); err != nil {
		return err
	}
	if output, err = filepath.Abs(output); err != nil {
		return err
	}
	if output, err = filepath.EvalSymlinks(output); err != nil {
		return err
	}
	identities := make(map[string]mutantIdentity, len(wrongDecoders))
	for i, decoder := range wrongDecoders {
		directory := filepath.Join(output, decoder.name)
		if err := os.Mkdir(directory, 0o700); err != nil {
			return fmt.Errorf("create wrong decoder %s: %w", decoder.name, err)
		}
		changed := filepath.Join(directory, "cloudsql.go")
		if err := os.WriteFile(changed, []byte(sources[i]), 0o600); err != nil {
			return err
		}
		overlay := filepath.Join(directory, "overlay.json")
		if err := writeJSON(overlay, map[string]map[string]string{"Replace": {source: changed}}); err != nil {
			return err
		}
		identities[decoder.name] = mutantIdentity{
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(sources[i]))),
			Overlay:      overlay,
			Test:         decoder.test,
			Phrase:       decoder.phrase,
		}
	}
	return writeJSON(filepath.Join(output, "identities.json"), map[string]any{
		"source_sha256": fmt.Sprintf("%x", sha256.Sum256(data)),
		"mutants":       identities,
	})
}

// writeJSON writes value as indented JSON, with no HTML escaping, to a new file.
func writeJSON(path string, value any) error {
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return err
	}
	return os.WriteFile(path, data.Bytes(), 0o600)
}
