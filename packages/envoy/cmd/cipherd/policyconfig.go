package main

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

const (
	policyConfigCommand           = "policy-config"
	policyConfigSettingsCommand   = "settings"
	policyConfigDescriptorCommand = "descriptor"
	settingsJSONFlag              = "settings-json"
	descriptorProfilesFlag        = "profiles"
	descriptorHeadFlag            = "head-descriptor-version"
	policyCandidateForm           = " [--" + descriptorProfilesFlag + " <candidate file> --" + descriptorHeadFlag + " <n>]"
)

const policyConfigForm = policyConfigCommand + " " + policyConfigSettingsCommand + "|" + policyConfigDescriptorCommand + " --" + settingsJSONFlag + " <file>" + policyCandidateForm

const policyConfigUsage = "broker: usage: broker " + policyConfigCommand + " " + policyConfigSettingsCommand + ", with no argument, or broker " +
	policyConfigCommand + " " + policyConfigDescriptorCommand + " --" + settingsJSONFlag + " <file>" + policyCandidateForm + ", the settings file one JSON object naming each setting " +
	policyConfigCommand + " " + policyConfigSettingsCommand + " prints and nothing else, each a string, \"\" for a setting left unset"

const policyDescriptorName = policyConfigCommand + " " + policyConfigDescriptorCommand

func runPolicyConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case policyConfigSettingsCommand:
			if len(args) == 1 {
				for _, name := range config.PolicySettings() {
					fmt.Fprintln(stdout, name)
				}
				return 0
			}
		case policyConfigDescriptorCommand:
			return runPolicyDescriptor(args[1:], stdout, stderr)
		}
	}
	fmt.Fprintln(stderr, policyConfigUsage)
	return 2
}

func runPolicyDescriptor(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+policyDescriptorName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, policyConfigUsage) }
	file := flags.String(settingsJSONFlag, "", "the settings file: one JSON object naming each setting policy-config settings prints, each a string, \"\" for a setting left unset")
	profilesPath := flags.String(descriptorProfilesFlag, "", "the profiles file of the candidate the digest is for, \"\" for a broker that reads none; with --"+descriptorHeadFlag)
	head := flags.Int(descriptorHeadFlag, 0, "the descriptor version of the policy head the candidate raises, 0 for a database with none; with --"+descriptorProfilesFlag)
	if err := flags.Parse(args); err != nil {
		return 2
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	path := strings.TrimSpace(*file)
	if flags.NArg() != 0 || path == "" {
		flags.Usage()
		return 2
	}
	if given[descriptorProfilesFlag] != given[descriptorHeadFlag] {
		fmt.Fprintf(stderr, "%s: --%s and --%s go together: the version of a candidate rests on both\n", policyDescriptorName, descriptorProfilesFlag, descriptorHeadFlag)
		return 2
	}
	if *head < 0 || *head > policy.DescriptorVersion {
		fmt.Fprintf(stderr, "%s: --%s %d is no version this binary reads: give 1 to %d, or 0 for a database with no head\n", policyDescriptorName, descriptorHeadFlag, *head, policy.DescriptorVersion)
		return 2
	}
	settings, faults := readSettingsFile(path)
	if len(faults) > 0 {
		for _, fault := range faults {
			fmt.Fprintf(stderr, "%s: --%s %s: %s\n", policyDescriptorName, settingsJSONFlag, path, fault)
		}
		flags.Usage()
		return 2
	}
	inputs, err := config.LoadPolicyInputs(func(name string) string { return settings[name] })
	if err != nil {
		fmt.Fprintf(stderr, "%s: --%s %s: %v\n", policyDescriptorName, settingsJSONFlag, path, err)
		return 1
	}
	version := policy.DescriptorVersion
	if given[descriptorHeadFlag] {
		var candidate policy.Profiles
		if candidatePath := strings.TrimSpace(*profilesPath); candidatePath != "" {
			if candidate, err = readProfilesFile(candidatePath, policy.ParseProfiles); err != nil {
				fmt.Fprintf(stderr, "%s: --%s: %v\n", policyDescriptorName, descriptorProfilesFlag, err)
				return 1
			}
		}
		version = policy.CandidateDescriptorVersion(*head, candidate.ConvertsPolicy())
	}
	line, err := descriptorLine(inputs, version)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyDescriptorName, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s\n", line)
	return 0
}

func readSettingsFile(path string) (map[string]string, []string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, []string{"cannot be read: " + fileerr.Class(err)}
	}
	var object map[string]jsontext.Value
	if err := jsonv2.Unmarshal(data, &object); err != nil || object == nil {
		return nil, []string{"is not one JSON object of strings, each key once"}
	}
	listed := config.PolicySettings()
	var faults []string
	for _, key := range slices.Sorted(maps.Keys(object)) {
		if !slices.Contains(listed, key) {
			faults = append(faults, fmt.Sprintf("%s is not a setting %s %s prints", key, policyConfigCommand, policyConfigSettingsCommand))
		}
	}
	settings := make(map[string]string, len(listed))
	for _, key := range listed {
		raw, named := object[key]
		if !named {
			faults = append(faults, fmt.Sprintf("names no %s, a setting %s %s prints: give \"\" for a setting left unset", key, policyConfigCommand, policyConfigSettingsCommand))
			continue
		}
		var value string
		if raw.Kind() != '"' || jsonv2.Unmarshal(raw, &value) != nil {
			faults = append(faults, fmt.Sprintf("%s is not a string", key))
			continue
		}
		settings[key] = value
	}
	return settings, faults
}

// descriptorLine is the line of one descriptor version, which is the newest but for a candidate
// that converts nothing over an unconverted head (policy.CandidateDescriptorVersion).
func descriptorLine(inputs config.PolicyInputs, version int) ([]byte, error) {
	_, digest, err := inputs.Configuration.DescriptorOf(version)
	if err != nil {
		return nil, err
	}
	members, err := inputs.Configuration.Inputs(version)
	if err != nil {
		return nil, err
	}
	return policy.CanonicalJSON(struct {
		Defaulted []string                  `json:"defaulted"`
		Version   int                       `json:"descriptor_version"`
		Digest    string                    `json:"digest"`
		Inputs    map[string]jsontext.Value `json:"inputs"`
	}{inputs.Defaulted, version, digest, members})
}

type configDescriptor struct {
	version int
	digest  string
	inputs  map[string]jsontext.Value
}

var descriptorMembers = []string{"defaulted", "descriptor_version", "digest", "inputs"}

func readDescriptorFile(path string) (configDescriptor, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return configDescriptor{}, fmt.Errorf("%s cannot be read: %s", path, fileerr.Class(err))
	}
	var object map[string]jsontext.Value
	if err := jsonv2.Unmarshal(data, &object); err != nil || object == nil {
		return configDescriptor{}, fmt.Errorf("%s is not one JSON object, the line %s prints", path, policyDescriptorName)
	}
	for _, name := range slices.Sorted(maps.Keys(object)) {
		if !slices.Contains(descriptorMembers, name) {
			return configDescriptor{}, fmt.Errorf("%s holds %s, which is no member of the line %s prints", path, name, policyDescriptorName)
		}
	}
	for _, name := range descriptorMembers {
		if _, held := object[name]; !held {
			return configDescriptor{}, fmt.Errorf("%s has no %s: it is not the line %s prints", path, name, policyDescriptorName)
		}
	}
	version, ok := policy.VersionMember(object["descriptor_version"])
	if !ok {
		return configDescriptor{}, fmt.Errorf("%s: descriptor_version is not a version, an integer from 1", path)
	}
	if version > policy.DescriptorVersion {
		return configDescriptor{}, fmt.Errorf("%s: descriptor_version %d is newer than descriptor_version %d, the newest this binary reads: run profiles check with the image that reads descriptor_version %d",
			path, version, policy.DescriptorVersion, version)
	}
	var defaulted []string
	if object["defaulted"].Kind() != '[' || jsonv2.Unmarshal(object["defaulted"], &defaulted) != nil || slices.Contains(defaulted, "") {
		return configDescriptor{}, fmt.Errorf("%s: defaulted is not an array of setting names", path)
	}
	d := configDescriptor{version: version}
	if object["digest"].Kind() != '"' || jsonv2.Unmarshal(object["digest"], &d.digest) != nil {
		return configDescriptor{}, fmt.Errorf("%s: digest is not a string", path)
	}
	var configuration policy.Configuration
	raw := object["inputs"].Clone()
	if raw.Kind() != '{' || jsonv2.Unmarshal(raw, &configuration, jsonv2.RejectUnknownMembers(true)) != nil || raw.Canonicalize() != nil {
		return configDescriptor{}, fmt.Errorf("%s: inputs is not the inputs of descriptor_version %d", path, version)
	}
	if d.inputs, err = configuration.Inputs(version); err != nil {
		return configDescriptor{}, fmt.Errorf("%s: %w", path, err)
	}
	canonical, err := policy.CanonicalJSON(d.inputs)
	if err != nil || !bytes.Equal(raw, canonical) {
		return configDescriptor{}, fmt.Errorf("%s: inputs is not the canonical inputs of descriptor_version %d, each member once, with its type, as %s prints them", path, version, policyDescriptorName)
	}
	_, recomputed, err := configuration.DescriptorOf(version)
	if err != nil {
		return configDescriptor{}, fmt.Errorf("%s: %w", path, err)
	}
	if recomputed != d.digest {
		return configDescriptor{}, fmt.Errorf("%s: its digest %s is not the digest of its descriptor_version and inputs, %s: the file changed after %s printed it", path, d.digest, recomputed, policyDescriptorName)
	}
	return d, nil
}

func configurationChanges(old, now configDescriptor) []string {
	was, is := old.inputs, now.inputs
	var changes []string
	if old.version != now.version {
		changes = append(changes, fmt.Sprintf("descriptor_version %d → %d", old.version, now.version))
	}
	members := maps.Clone(is)
	maps.Copy(members, was)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		before, wasHeld := was[name]
		after, isHeld := is[name]
		if wasHeld && isHeld && bytes.Equal(before, after) {
			continue
		}
		changes = append(changes, fmt.Sprintf("%s %s → %s", name, inputValue(before, wasHeld), inputValue(after, isHeld)))
	}
	return changes
}

func inputValue(value jsontext.Value, held bool) string {
	if !held {
		return "absent"
	}
	return string(value)
}
