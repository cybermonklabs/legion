package main

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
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

// policyConfigCommand and its two words print the broker's policy settings list and a settings
// file's policy descriptor instead of serving: `broker policy-config settings` and `broker
// policy-config descriptor --settings-json <file>`.
const (
	policyConfigCommand           = "policy-config"
	policyConfigSettingsCommand   = "settings"
	policyConfigDescriptorCommand = "descriptor"
	settingsJSONFlag              = "settings-json"
)

// policyConfigForm is the subcommand as a person writes it, which its usage line and the unknown
// subcommand's line name.
const policyConfigForm = policyConfigCommand + " " + policyConfigSettingsCommand + "|" + policyConfigDescriptorCommand + " --" + settingsJSONFlag + " <file>"

// policyConfigUsage is the one line every usage error of the subcommand prints.
const policyConfigUsage = "broker: usage: broker " + policyConfigCommand + " " + policyConfigSettingsCommand + ", with no argument, or broker " +
	policyConfigCommand + " " + policyConfigDescriptorCommand + " --" + settingsJSONFlag + " <file>, one JSON object naming each setting " +
	policyConfigCommand + " " + policyConfigSettingsCommand + " prints and nothing else, each a string, \"\" for a setting left unset"

// policyDescriptorName opens every line the descriptor writes on stderr.
const policyDescriptorName = policyConfigCommand + " " + policyConfigDescriptorCommand

// runPolicyConfig runs `policy-config settings` or `policy-config descriptor`, the producer of the
// configuration identity a deployment compares before it rolls out (profiles check --config and
// --against-config).
//
// settings prints the fixed list of settings the broker's policy parse reads in this build
// (config.PolicySettings), one name a line: the names a settings file must hold.
//
// descriptor reads the settings file --settings-json names and nothing else, never the process
// environment, through the parse the boot runs (config.LoadPolicyInputs, the getenv it is given
// answering the file's values alone), and prints one RFC 8785 line (descriptorLine): the
// descriptor's version, its digest, its inputs with each default resolved, and defaulted, the
// settings the file gives "" that took this binary's defaults, which no digest covers. The file is
// one JSON object of strings naming every listed setting, "" for one the deployment leaves unset.
// A usage error is exit 2, and so is a file that is not such an object, a key outside the list and
// a listed setting the file leaves out, each named by its key and never its value, so a misspelled
// or credential-bearing setting is refused rather than ignored and a forgotten one takes no default
// in silence. A value the parser refuses is exit 1, in the parser's words, which quote no
// credential: the list holds none. It opens no database, network connection or credential and
// binds nothing.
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

// runPolicyDescriptor is `policy-config descriptor` (runPolicyConfig).
func runPolicyDescriptor(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+policyDescriptorName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, policyConfigUsage) }
	file := flags.String(settingsJSONFlag, "", "the settings file: one JSON object naming each setting policy-config settings prints, each a string, \"\" for a setting left unset")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	path := strings.TrimSpace(*file)
	if flags.NArg() != 0 || path == "" {
		flags.Usage()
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
	line, err := descriptorLine(inputs)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", policyDescriptorName, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s\n", line)
	return 0
}

// readSettingsFile reads a settings file: one JSON object of strings whose keys are exactly
// config.PolicySettings. Each fault is named by its key, never its value, and none quotes the
// file's bytes, since a settings file may hold a credential pasted where it does not belong: a
// file that is not one such object (a value of another type among it), each key outside the list,
// and each listed setting the file does not name.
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

// descriptorLine is the line `policy-config descriptor` prints for inputs, RFC 8785 throughout
// (policy.CanonicalJSON): descriptor_version, digest (policy.Configuration.Descriptor, the one
// function the boot computes it with), inputs, the canonical inputs that digest covers, and
// defaulted, which it does not.
func descriptorLine(inputs config.PolicyInputs) ([]byte, error) {
	_, digest, err := inputs.Configuration.Descriptor()
	if err != nil {
		return nil, err
	}
	return policy.CanonicalJSON(struct {
		Defaulted []string             `json:"defaulted"`
		Version   int                  `json:"descriptor_version"`
		Digest    string               `json:"digest"`
		Inputs    policy.Configuration `json:"inputs"`
	}{inputs.Defaulted, policy.DescriptorVersion, digest, inputs.Configuration.Resolved()})
}

// configDescriptor is one descriptor file profiles check's --config or --against-config names, as
// readDescriptorFile read it and recomputed its digest: its version, its digest and its inputs,
// with each member a later version added at its zero value.
type configDescriptor struct {
	version int
	digest  string
	inputs  policy.Configuration
}

// descriptorMembers are the members of the line policy-config descriptor prints, each of which a
// descriptor file holds.
var descriptorMembers = []string{"defaulted", "descriptor_version", "digest", "inputs"}

// readDescriptorFile reads a descriptor file, the line policy-config descriptor printed, and
// holds it to what that command prints: one JSON object of the four members, a descriptor_version
// this binary reads (a version member, policy.VersionMember, from 1 through
// policy.DescriptorVersion; a newer one is refused, naming the image to run the check with),
// inputs that are that version's canonical inputs (policy.Configuration.Inputs), each member
// present with its type and none a later version added, and a digest that is the one its
// descriptor_version and inputs give (policy.Configuration.DescriptorOf). defaulted is read for its
// type and compared by nothing.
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
	// The inputs are policy.Configuration as the file's version holds it, held to that version's
	// canonical form, so a member left out, given twice, of another type, added, or added only by
	// a later version is refused rather than read as its zero value.
	raw := object["inputs"].Clone()
	if raw.Kind() != '{' || jsonv2.Unmarshal(raw, &d.inputs, jsonv2.RejectUnknownMembers(true)) != nil || raw.Canonicalize() != nil {
		return configDescriptor{}, fmt.Errorf("%s: inputs is not the inputs of descriptor_version %d", path, version)
	}
	members, err := d.inputs.Inputs(version)
	if err != nil {
		return configDescriptor{}, fmt.Errorf("%s: %w", path, err)
	}
	canonical, err := policy.CanonicalJSON(members)
	if err != nil || !bytes.Equal(raw, canonical) {
		return configDescriptor{}, fmt.Errorf("%s: inputs is not the canonical inputs of descriptor_version %d, each member once, with its type, as %s prints them", path, version, policyDescriptorName)
	}
	_, recomputed, err := d.inputs.DescriptorOf(version)
	if err != nil {
		return configDescriptor{}, fmt.Errorf("%s: %w", path, err)
	}
	if recomputed != d.digest {
		return configDescriptor{}, fmt.Errorf("%s: its digest %s is not the digest of its descriptor_version and inputs, %s: the file changed after %s printed it", path, d.digest, recomputed, policyDescriptorName)
	}
	return d, nil
}

// configurationChanges is how old and now differ, in order: "descriptor_version <old> → <new>"
// where the two versions differ, then each member of either's inputs (policy.Configuration.Inputs,
// at its own version) whose value differs, in member order, as "<member> <old> → <new>", each
// value as its canonical JSON and a member one version does not hold as absent.
func configurationChanges(old, now configDescriptor) ([]string, error) {
	was, err := old.inputs.Inputs(old.version)
	if err != nil {
		return nil, err
	}
	is, err := now.inputs.Inputs(now.version)
	if err != nil {
		return nil, err
	}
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
	return changes, nil
}

// inputValue is a member's canonical JSON as a configuration change writes it, or absent where
// the descriptor's version does not hold the member.
func inputValue(value jsontext.Value, held bool) string {
	if !held {
		return "absent"
	}
	return string(value)
}

// canonicalMembers is each member of v's RFC 8785 JSON (policy.CanonicalJSON) by name, its value
// as its RFC 8785 JSON, or refusal where that JSON is not one object.
func canonicalMembers(v any, refusal string) (map[string]jsontext.Value, error) {
	data, err := policy.CanonicalJSON(v)
	if err != nil {
		return nil, err
	}
	var members map[string]jsontext.Value
	if err := jsonv2.Unmarshal(data, &members); err != nil {
		return nil, errors.New(refusal)
	}
	return members, nil
}
