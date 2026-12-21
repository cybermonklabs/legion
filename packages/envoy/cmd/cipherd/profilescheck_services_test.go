// profilescheck_services_test.go holds `profiles check --secrets-json` to the load's and the
// boot's rules of a GitHub source's github-owners tag and of the deployment's registered services,
// on a set of GitHub profiles shaped as a deployment serves its merge bot: one github-app source,
// profiles of it that a registered service asks for, each cut to one repository, one a person asks
// for, and one of the source's installations.
package main

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// mergeService is the registered service the merge bot's profiles serve, and mergePerson the
// person who owns the App and asks for its scratch and installations profiles.
const (
	mergeService = "merge-writer"
	mergePerson  = "ada@example.com"
)

// mergeApp is the github-app source MERGE_APP, its github-owners tag naming the two accounts its
// profiles reach, with tags over its owner, tier, type and github-owners; a tag given "" is taken
// out, as a store without that tag holds it.
func mergeApp(tags map[string]string) memory.Secret {
	s := policytest.TypeSecret("MERGE_APP", mergePerson, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	s.Tags[policy.TagGitHubOwners] = "acme example-org"
	maps.Copy(s.Tags, tags)
	maps.DeleteFunc(s.Tags, func(_, value string) bool { return value == "" })
	return s
}

// mergeBlock is a merge-bot profile's github block: the account example-org, cut to its one
// repository, with write on its contents and pull requests and the metadata read GitHub grants
// every token.
const mergeBlock = `"github": {"accounts": ["example-org"], "repositories": ["example-org/app"], "permissions": {"contents": "write", "metadata": "read", "pull_requests": "write"}, "value": "token"}`

// mergeProfiles is the deployed-shaped set over MERGE_APP: the App by its own name, two profiles
// the registered service asks for, a scratch profile and an installations profile the person asks
// for, then extra, each one entry's JSON.
func mergeProfiles(extra ...string) string {
	return policytest.ProfilesFile(append([]string{
		`{"name": "MERGE_APP", "requesters": ["` + mergePerson + `"], "github": {"accounts": ["acme", "example-org"], "permissions": {"metadata": "read"}}}`,
		`{"name": "MERGE_BOT_STAGE", "source": "MERGE_APP", "tier": "agent", "requesters": ["` + mergeService + `"], ` + mergeBlock + `}`,
		`{"name": "MERGE_BOT_LAND", "source": "MERGE_APP", "tier": "agent", "requesters": ["` + mergeService + `"], ` + mergeBlock + `}`,
		`{"name": "MERGE_BOT_SCRATCH", "source": "MERGE_APP", "tier": "agent", "requesters": ["` + mergePerson + `"], "github": {"accounts": ["example-org"], "repositories": ["example-org/scratch"], "permissions": {"contents": "write", "metadata": "read"}, "value": "token"}}`,
		`{"name": "MERGER", "source": "MERGE_APP", "tier": "agent", "requesters": ["` + mergePerson + `"], "github": {"accounts": ["acme", "example-org"], "permissions": {"metadata": "read"}, "value": "installations"}}`,
	}, extra...)...)
}

// mergeFaults is each fault of a source's github-owners tag and of the registered services that
// the load refuses a name of the merge set for, as a row of the load and the check (loadRow), and
// last the control: the set itself, with MERGE_APP owned by the registered service and its
// requesters tag naming that service beside the person, which the load serves whole.
func mergeFaults() []struct {
	name string
	loadRow
} {
	set := mergeProfiles()
	return []struct {
		name string
		loadRow
	}{
		{"a GitHub App source with no github-owners tag", loadRow{
			file: set, store: []memory.Secret{mergeApp(map[string]string{policy.TagGitHubOwners: ""})},
			secret: "MERGE_APP", reason: policy.ReasonGitHubOwnersMissing,
		}},
		{"a merge-bot profile of a source with no github-owners tag", loadRow{
			file: set, store: []memory.Secret{mergeApp(map[string]string{policy.TagGitHubOwners: ""})},
			profile: "MERGE_BOT_STAGE", reason: policy.ReasonProfileSourceMissing,
		}},
		{"a github-owners tag separated by a comma", loadRow{
			file: set, store: []memory.Secret{mergeApp(map[string]string{policy.TagGitHubOwners: "acme,example-org"})},
			secret: "MERGE_APP", reason: policy.ReasonGitHubOwnersMalformed,
		}},
		{"a profile's github account the source's github-owners does not name", loadRow{
			file:  mergeProfiles(`{"name": "MERGE_BOT_OTHER", "source": "MERGE_APP", "tier": "agent", "requesters": ["` + mergeService + `"], "github": {"accounts": ["other-org"], "repositories": ["other-org/app"], "permissions": {"contents": "write", "metadata": "read"}, "value": "token"}}`),
			store: []memory.Secret{mergeApp(nil)}, profile: "MERGE_BOT_OTHER", reason: policy.ReasonProfileBlockMismatch,
		}},
		{"a profile of a GitHub App source with no github block", loadRow{
			file:  mergeProfiles(`{"name": "MERGE_BOT_BARE", "source": "MERGE_APP", "tier": "agent", "requesters": ["` + mergeService + `"]}`),
			store: []memory.Secret{mergeApp(nil)}, profile: "MERGE_BOT_BARE", reason: policy.ReasonProfileBlockMismatch,
		}},
		{"an owner tag naming a service the deployment does not register", loadRow{
			file: set, store: []memory.Secret{mergeApp(map[string]string{policy.TagOwner: "merge-owner"})},
			secret: "MERGE_APP", reason: policy.ReasonOwnerTagMalformed,
		}},
		{"a requesters tag naming a service the deployment does not register", loadRow{
			file: set, store: []memory.Secret{mergeApp(map[string]string{policy.TagRequesters: mergeService + " merge-reader " + mergePerson})},
			secret: "MERGE_APP", reason: policy.ReasonRequestersMalformed,
		}},
		{"the control: the merge set, its App owned by the registered service", loadRow{
			file: set, store: []memory.Secret{mergeApp(map[string]string{policy.TagOwner: mergeService, policy.TagRequesters: mergeService + " " + mergePerson})},
		}},
	}
}

// TestProfilesCheckRefusesWhatTheLoadRefusesOfAGitHubSourceAndTheServices runs each of mergeFaults
// through the load of a deployment that registers mergeService and through the check given the
// store's tags and that deployment's configuration (loadRow.holdsUnder): the check must refuse
// each fault naming the subject with the load's reason and detail, and pass the control. The load
// reads a typed source's github-owners tag, its owner tag and its requesters tag against the
// registered services, and holds a profile's github block to the source's github-owners, with the
// same functions the check reads them with.
func TestProfilesCheckRefusesWhatTheLoadRefusesOfAGitHubSourceAndTheServices(t *testing.T) {
	t.Parallel()
	for _, c := range mergeFaults() {
		t.Run(c.name, func(t *testing.T) {
			c.holdsUnder(t, []string{mergeService})
		})
	}
}

// TestProfilesCheckRefusesAProfileNamingAServiceTheBootDoesNotRegister: a merge-bot profile whose
// requesters name a service the deployment does not register is refused by the boot, which reads
// the file with its registered services (readProfiles, Profiles.CheckRequesters). The check, given
// the store's tags and the deployment's configuration, refuses the file in the boot's words and
// writes no report. The control registers that service too, and both the boot and the check take
// the file.
func TestProfilesCheckRefusesAProfileNamingAServiceTheBootDoesNotRegister(t *testing.T) {
	t.Parallel()
	file := mergeProfiles(`{"name": "MERGE_BOT_READ", "source": "MERGE_APP", "tier": "agent", "requesters": ["merge-reader"], ` + mergeBlock + `}`)
	store := gcloudList(t, []memory.Secret{mergeApp(nil)})
	path := profilesFile(t, atGeneration(t, file, 1))
	against := profilesFile(t, file)

	_, err := readProfiles(path, []string{mergeService})
	if err == nil {
		t.Fatal("the boot takes a profile naming merge-reader, which the deployment does not register; the test compares nothing")
	}
	refusal := errors.Unwrap(err)
	if refusal == nil || !strings.Contains(refusal.Error(), "merge-reader") {
		t.Fatalf("the boot refuses the file with %v; want the requesters refusal naming merge-reader", err)
	}
	code, stdout, stderr := runCheck(t, append([]string{path, "--secrets-json", store, "--against", against}, configFlags(t, mergeService)...)...)
	if want := profilesCheckName + ": " + path + ": " + refusal.Error() + "\n"; code != 1 || stdout != "" || stderr != want {
		t.Fatalf("the check of a profile naming an unregistered service = exit %d, stdout %q, stderr %q; want exit 1, no report and %q", code, stdout, stderr, want)
	}

	if _, err := readProfiles(path, []string{mergeService, "merge-reader"}); err != nil {
		t.Fatalf("the boot that registers merge-reader refuses the file: %v", err)
	}
	code, _, stderr = runCheck(t, append([]string{path, "--secrets-json", store, "--against", against}, configFlags(t, mergeService, "merge-reader")...)...)
	if code != 0 || stderr != "" {
		t.Fatalf("the check of the deployment that registers merge-reader = exit %d, stderr %q; want exit 0", code, stderr)
	}
}

// TestProfilesCheckSaysEachServiceItDidNotHoldToTheRegisteredOnes: given the store's tags and no
// configuration, the check has no registered services to hold a name to, so it writes one line
// for each secret and each profile that names a service, saying its tie to the registered services
// was not checked, the way it writes a dpop block's tie to its private destinations when it is not
// given them; and it exits as it would without the lines. A run given the configuration writes
// none of them.
func TestProfilesCheckSaysEachServiceItDidNotHoldToTheRegisteredOnes(t *testing.T) {
	t.Parallel()
	file := mergeProfiles()
	store := gcloudList(t, []memory.Secret{mergeApp(map[string]string{policy.TagOwner: mergeService, policy.TagRequesters: mergeService + " " + mergePerson})})
	notChecked := func(subject string) string {
		return profilesCheckName + ": " + subject + " names the service " + mergeService + "; its tie to the registered services was not checked (no --" + configFlag + ")"
	}
	want := []string{notChecked(`secret "MERGE_APP"`), notChecked(`profile "MERGE_BOT_STAGE"`), notChecked(`profile "MERGE_BOT_LAND"`)}

	code, stdout, stderr := runCheck(t, profilesFile(t, file), "--secrets-json", store)
	if got := notCheckedLines(stdout); code != 0 || stderr != "" || !slices.Equal(got, want) {
		t.Fatalf("the check with no configuration = exit %d, stderr %q, lines %q; want exit 0, no stderr and %q", code, stderr, got, want)
	}
	code, stdout, stderr = runCheck(t, append([]string{profilesFile(t, atGeneration(t, file, 1)), "--secrets-json", store, "--against", profilesFile(t, file)}, configFlags(t, mergeService)...)...)
	if got := notCheckedLines(stdout); code != 0 || stderr != "" || len(got) != 0 {
		t.Fatalf("the check with the configuration = exit %d, stderr %q, lines %q; want exit 0 and no such line", code, stderr, got)
	}
}

// notCheckedLines is each line of out that says a service's tie to the registered services was
// not checked.
func notCheckedLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "its tie to the registered services was not checked") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestProfilesCheckWithoutTheStoreListKeepsTodaysRules: with no --secrets-json the check reads no
// tag, and holds no name to the registered services, so none of the faults of mergeFaults, nor a
// profile naming a service the deployment does not register, is refused, with or without the
// configuration: the check takes each file the rows read with exit 0, nothing on stderr and no
// line of the registered services, as it did before it read them.
func TestProfilesCheckWithoutTheStoreListKeepsTodaysRules(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"a profile naming a service the deployment does not register": mergeProfiles(`{"name": "MERGE_BOT_READ", "source": "MERGE_APP", "tier": "agent", "requesters": ["merge-reader"], ` + mergeBlock + `}`),
	}
	for _, c := range mergeFaults() {
		files[c.name] = c.file
	}
	for name, file := range files {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, args := range [][]string{
				{profilesFile(t, file)},
				append([]string{profilesFile(t, atGeneration(t, file, 1)), "--against", profilesFile(t, file)}, configFlags(t, mergeService)...),
			} {
				code, stdout, stderr := runCheck(t, args...)
				if code != 0 || stderr != "" || len(notCheckedLines(stdout)) != 0 {
					t.Fatalf("the check with no --secrets-json = exit %d, stderr %q; want exit 0, nothing on stderr and no line of the registered services:\n%s", code, stderr, stdout)
				}
			}
		})
	}
}
