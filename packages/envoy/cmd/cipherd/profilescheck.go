package main

import (
	"cmp"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// profilesCommand and profilesCheckCommand are the two words that read a profiles file instead of
// serving: `broker profiles check`.
const (
	profilesCommand      = "profiles"
	profilesCheckCommand = "check"
)

// profilesCheckForm is the subcommand as a person writes it, which its usage line and every
// message that points at it name.
const profilesCheckForm = profilesCommand + " " + profilesCheckCommand + " <file> [--against <old file>] [--secrets-json <file>] [--private-upstream '<host>=<url> ...' [--cluster-ranges <CIDR prefixes>]] [--" +
	configFlag + " <descriptor> --" + againstConfigFlag + " <old descriptor>]"

// profilesCheckUsage is the one line every usage error of the subcommand prints, in the form the
// end-sessions usage line takes.
const profilesCheckUsage = "broker: usage: broker " + profilesCheckForm + ", one profiles file and nothing else"

// profilesCheckName opens every line the subcommand writes.
const profilesCheckName = profilesCommand + " " + profilesCheckCommand

// privateUpstreamFlag is the flag that gives the subcommand the private destinations, the value
// BROKER_PROXY_PRIVATE_UPSTREAM gives the broker.
const privateUpstreamFlag = "private-upstream"

// clusterRangesFlag is the flag that gives the subcommand the broker's cluster ranges, the value
// BROKER_AIRLOCK_CLUSTER_RANGES gives the broker, against which each private destination's address
// is judged.
const clusterRangesFlag = "cluster-ranges"

// configFlag and againstConfigFlag are the flags that give the subcommand the policy
// configuration's two descriptors, each the line `policy-config descriptor` prints: the
// configuration the file is deployed with, and the one in force beside the --against file.
const (
	configFlag        = "config"
	againstConfigFlag = "against-config"
)

// configNotCompared names the comparison a run without --config and --against-config does not
// make.
const configNotCompared = "the policy configuration was not compared (no --" + configFlag + " and --" + againstConfigFlag + ")"

// removedAirlockCheckCommand is the subcommand that checked the airlock's rules file, which the
// profiles file replaced: it is refused naming `profiles check`, so a deployment's pull-request
// check that still runs it fails rather than reading a file of the old shape.
const removedAirlockCheckCommand = "airlock-check"

// runProfilesCheck reads the profiles file args names and says whether the broker would serve it,
// with the broker's own reader and no second reader of the format: policy.ParseProfiles, which the
// boot runs too and which holds the results profile to its shape, a name and a proxy block of kind
// dpop, and then the boot's own check of the dpop blocks - every rule of a dpop block the file
// alone decides (config.MintedEntryRules) - and the policy load's own rules for each name behind
// Cipher's proxy,
// so there is no second reader or copy of its rules. What this agrees to is exactly what the boot
// agrees to but for the reads it has no setting for: each requester service against the deployment's
// registered services (readProfiles), which it checks only when --secrets-json gives it the store's
// tags and --config the registered services, each dpop block's host against the private destinations
// (config.ProxyMintedRules), which it checks only when --private-upstream gives it the destinations,
// each destination's address against the broker's cluster ranges, which it checks only when
// --cluster-ranges gives it them too, and the source tags, which it reads only with --secrets-json.
// A pull request that changes the
// deployment's profiles.json runs it, so the file a reviewer is asked to read is one the broker has
// already agreed to serve.
//
// --private-upstream takes the value BROKER_PROXY_PRIVATE_UPSTREAM gives the broker, <host>=<url>
// entries read by the parser config.Load reads the setting with (config.ParsePrivateUpstreams),
// and holds the file to config.ProxyMintedRules with those destinations, the check the boot of a
// broker with them makes: each dpop block binds a destination's host, and each destination needs a
// dpop block. It holds each destination to the boot's address rule too
// (config.PrivateUpstreamDialable, netaddr.DestinationRefusal): localhost and an address a
// destination is on no broker - loopback, link-local, the metadata servers, an IPv6 form that
// carries an IPv4 address and the rest of netaddr.DestinationNever - are refused as the boot
// refuses them. --cluster-ranges takes the value BROKER_AIRLOCK_CLUSTER_RANGES gives the broker,
// read by the parser config.Load reads that setting with (config.ParseAirlockClusterRanges), and
// with it the rule is the boot's whole one: an address outside the private ranges and outside
// every range given is refused, and one inside a range given is valid. Without it, such an
// address, which only a broker's BROKER_AIRLOCK_CLUSTER_RANGES admit, is valid with one line, per
// destination, that says it was not judged against the cluster ranges (no --cluster-ranges); a
// private address and a name need no range and get no such line. --cluster-ranges given empty is
// a broker given no ranges, and without a --private-upstream that names a destination it is a
// usage error, since the ranges judge nothing else here. Without --private-upstream, or with it
// blank, a file that holds dpop blocks is still valid, and the report says, in one line for each
// block after the line that says so, which host the block binds and that its tie to
// BROKER_PROXY_PRIVATE_UPSTREAM was not checked, since this run did not see the destinations.
//
// On a file it would serve it writes the report on stdout: what the file adds and removes against
// the file --against names, or against an empty profiles file, by which a whole file reads as
// added; first the kinds, then the profiles, then the namespaces. A kind or profile added or
// removed is written whole, every field of it, the ones the file leaves out among them, and a block
// a profile does not have as that block's none. For one both files hold it writes each value of a
// list added or removed and each other field as old → new. Every field decides what a credential
// may reach or who may have it, so what is left for the reviewer is whether each is right. A
// namespace added or removed is one line, since a namespace is a name alone; and a file that
// declares namespaces gets, after the line that says it is valid, one line naming them all on
// every run, whether or not they changed, since which namespaces are the deployment's own and no
// person's decides who may own each dotted name in them.
//
// On a file it would not serve it exits 1 with one line on stderr per fault naming the file and
// what the refusal says: a file ParseProfiles refuses (naming the kind or the profile and the field,
// or the parse position for a file that is not JSON, the results profile in any shape but its own
// among them); a dpop block the boot refuses for its shape (config.MintedEntryRules); and each fault
// for which the policy load
// refuses a name behind the proxy, in the load's words (proxyFaults). The file gives a profile's
// proxy string; a source's tags are in the store, which --secrets-json reads, the output of `gcloud
// secrets list --format='json(name,annotations,expireTime)'` for the agent secrets, in which a
// secret with an expireTime is scheduled for deletion and is not read, as the load's list leaves
// it out. Without --secrets-json a profile with
// a proxy string is held to all the file decides of it, and one with none, in a file that declares
// a kind, to nothing, since its kind is its source's tag: such a profile gets an UNKNOWN line, and
// a run that refuses nothing exits 3 (exitUnknown) after the whole report, never 0.
//
// With --secrets-json and --config, each service a secret or a profile names is held to the
// registered services of the configuration the file is deployed with, the descriptor --config
// names: first the boot's own read of the file's requesters (policy.Profiles.CheckRequesters),
// which exits 1 in the boot's words, then the load's owner and requesters rules (proxyFaults). With
// --secrets-json and no --config, each secret and then each profile that names a service gets one
// line naming the services, whose tie to the registered services was not checked; the run exits as
// it would without those lines, as for the private destinations. Without --secrets-json, no name is
// held to the registered services.
//
// A usage error is exit 2 and the usage line, and so is a --private-upstream value that is not one
// BROKER_PROXY_PRIVATE_UPSTREAM takes - one its parser refuses, or a destination whose address the
// boot refuses - and a --cluster-ranges value its parser refuses, each with the refusal, which
// quotes no part of a URL a credential can sit in and no element of the ranges. It reads no
// configuration, opens no database and binds nothing: the file, the --against file, the
// --secrets-json file, the two descriptor files and the flags are all it reads.
//
// With --against it also writes, under the heading widens, each row of a name's allow under the
// file that its allow under the old file does not cover (proxyrules.Covers), for each name behind
// the proxy under both, and each host the change adds to a name (servingOf); with no tags read, in
// place of the names behind a kind by their own tag, each kind both files declare (writeWidens). A
// widening and an added host are listed, not refused: the reviewer reads them, and a gate that must
// see none reads the list. With --secrets-json it writes each secret's proxy and proxy-narrowed
// tags and each name behind the proxy under the old file, with how the file serves it, and exits 1
// when one leaves it.
// The old file is decoded and held to no rule (policy.DecodeProfiles): it may be one this broker
// refuses, proxy blocks the kinds replaced among them (policy.Profiles.LegacyProxy), and the report
// would otherwise refuse the pull request that moves it to kinds.
//
// With --against it also orders the change by the files' generations (policy.Profiles.Generation)
// and compares the policy configuration the two run with: --config names the descriptor of the
// configuration the file is deployed with and --against-config the one in force, each the line
// `policy-config descriptor` prints, which it reads at each version up to this binary's own
// descriptor version and recomputes the digest of at that version (readDescriptorFile), refusing a
// newer version or a digest that does not match with exit 1. The report writes the generation,
// old → new, and the configuration's digest, the descriptor version where it changed and each
// input that changed, old → new, a member one version does not hold as absent
// (configurationChanges). A changed file needs a greater generation, and so does a changed
// configuration: at an equal generation a file or a configuration that differs exits 1 naming it,
// and a lower generation exits 1 whatever changed. At an equal generation without the two
// descriptors it cannot know whether the configuration changed, and writes an UNKNOWN line saying
// it was not compared and exits 3 (exitUnknown), never 0; at a greater generation it writes that
// the configuration was not compared and passes. One of the two flags without the other, or both
// without --against, is a usage error. Run it with the image whose descriptor version is the higher
// of the two. A file checked alone is validated alone: no generation, configuration or UNKNOWN line
// of theirs.
//
// A dpop block's tie to a private destination is the boot's to check with its own
// BROKER_PROXY_PRIVATE_UPSTREAM: given that value as --private-upstream, this runs the boot's whole
// check (config.ProxyMintedRules); without it, it writes one line per dpop block saying the tie was
// not checked. A usage error, a --private-upstream value that setting does not take among them, is
// exit 2 and the usage line. It reads no configuration, opens no database and binds nothing.
func runProfilesCheck(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+profilesCheckName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, profilesCheckUsage) }
	against := flags.String("against", "", "the profiles file in force now, the one the report is made against")
	secretsJSON := flags.String("secrets-json", "", "the agent secrets, their annotations and the expireTime of one scheduled for deletion, as gcloud secrets list --format='json(name,annotations,expireTime)' prints them: the policy load's rules read each secret's owner, type (or the older kind), max-grant, default-grant, github-owners, requesters, proxy-narrowed and proxy tags, and a secret with an expireTime is not read, as the load's list leaves it out")
	upstreamFlag := flags.String(privateUpstreamFlag, "", "the <host>=<url> entries the broker's BROKER_PROXY_PRIVATE_UPSTREAM holds, against which the dpop blocks' hosts and each destination's address are checked")
	clusterRanges := flags.String(clusterRangesFlag, "", "the value BROKER_AIRLOCK_CLUSTER_RANGES gives the broker, comma-separated CIDR prefixes, against which each destination's address is checked")
	newConfig := flags.String(configFlag, "", "the line `policy-config descriptor` prints for the configuration the file is deployed with, computed with the image that deploys it, whose registered services a --secrets-json run holds each service a secret or a profile names to")
	oldConfig := flags.String(againstConfigFlag, "", "the line `policy-config descriptor` prints for the configuration in force beside the --against file, computed with the image that runs it")
	path, ok := oneFileArg(flags, args)
	if !ok {
		return 2
	}
	againstPath := strings.TrimSpace(*against)
	compared := againstPath != ""
	// The two descriptors come together and beside --against, which they compare the
	// configuration of; a flag given blank names no file.
	configured := false
	flags.Visit(func(f *flag.Flag) { configured = configured || f.Name == configFlag || f.Name == againstConfigFlag })
	newConfigPath, oldConfigPath := strings.TrimSpace(*newConfig), strings.TrimSpace(*oldConfig)
	switch {
	case configured && (newConfigPath == "" || oldConfigPath == ""):
		fmt.Fprintf(stderr, "%s: --%s and --%s name the two descriptors of one comparison, each a file, and are given together\n", profilesCheckName, configFlag, againstConfigFlag)
		flags.Usage()
		return 2
	case configured && !compared:
		fmt.Fprintf(stderr, "%s: --%s and --%s compare the configuration beside the file --against names, and were given without --against\n", profilesCheckName, configFlag, againstConfigFlag)
		flags.Usage()
		return 2
	}
	// The destinations are read here and not by a flag.Value, whose refusal the flag package
	// writes with the value quoted whole: config.ParsePrivateUpstreams, the parser config.Load
	// reads the setting with, refuses quoting no part of a URL a credential can sit in. A flag
	// given blank names no destination, as the setting does.
	rangesGiven := false
	flags.Visit(func(f *flag.Flag) { rangesGiven = rangesGiven || f.Name == clusterRangesFlag })
	text := strings.TrimSpace(*upstreamFlag)
	upstreamGiven := text != ""
	var upstreams []config.PrivateUpstream
	if upstreamGiven {
		var err error
		if upstreams, err = config.ParsePrivateUpstreams(text); err != nil {
			fmt.Fprintf(stderr, "%s: --%s: %v\n", profilesCheckName, privateUpstreamFlag, err)
			flags.Usage()
			return 2
		}
	}
	// The cluster ranges are read the same way, by the parser config.Load reads the setting with,
	// which names an element's position and never the element. They judge the destinations'
	// addresses and nothing else here, so without a destination they are a usage error rather than
	// a flag that checks nothing; given empty, they are a broker given no ranges.
	var ranges []netip.Prefix
	if rangesGiven {
		if !upstreamGiven {
			fmt.Fprintf(stderr, "%s: --%s judges the address of each destination --%s gives, and was given without one\n", profilesCheckName, clusterRangesFlag, privateUpstreamFlag)
			flags.Usage()
			return 2
		}
		var err error
		if ranges, err = config.ParseAirlockClusterRanges(*clusterRanges); err != nil {
			fmt.Fprintf(stderr, "%s: --%s: %v\n", profilesCheckName, clusterRangesFlag, err)
			flags.Usage()
			return 2
		}
	}
	// Each destination's address, held as the boot holds it: given the cluster ranges, the boot's
	// whole rule; without them, an address a destination is on no broker is refused, and one only
	// the cluster ranges could admit is said not to be judged against them. A destination whose
	// address the boot refuses is no value BROKER_PROXY_PRIVATE_UPSTREAM takes, so its refusal is
	// a usage error, as the parser's is.
	var unjudged []netip.Addr
	for _, upstream := range upstreams {
		var (
			addr netip.Addr
			err  error
		)
		if rangesGiven {
			err = config.PrivateUpstreamDialable(upstream, nil, ranges)
		} else {
			addr, err = config.PrivateUpstreamRefusedOnEveryBroker(upstream)
		}
		if err != nil {
			fmt.Fprintf(stderr, "%s: --%s: %v\n", profilesCheckName, privateUpstreamFlag, err)
			flags.Usage()
			return 2
		}
		if addr.IsValid() {
			unjudged = append(unjudged, addr)
		}
	}
	now, err := readProfilesFile(path, policy.ParseProfiles)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", profilesCheckName, err)
		return 1
	}
	// The dpop blocks, held as the boot holds them: every rule the file alone decides
	// (config.MintedEntryRules), and, given the destinations, the boot's whole check of the blocks
	// against them (config.ProxyMintedRules), of which those rules are the first part. The results
	// profile's shape is the parser's above; the boot's one rule of its own for that profile, that
	// result entries need it (config.ResultsEntryRules), reads a setting this command has none of.
	rules := now.FileRules()
	if upstreamGiven {
		err = config.ProxyMintedRules(rules, upstreams)
	} else {
		err = config.MintedEntryRules(rules)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", profilesCheckName, path, err)
		return 1
	}
	var tags *storeTags
	if name := strings.TrimSpace(*secretsJSON); name != "" {
		if tags, err = readStoreTags(name); err != nil {
			fmt.Fprintf(stderr, "%s: --secrets-json %v\n", profilesCheckName, err)
			return 1
		}
	}
	var newDescriptor, oldDescriptor *configDescriptor
	readDescriptors := func() bool {
		for _, d := range []struct {
			flag, path string
			into       **configDescriptor
		}{{configFlag, newConfigPath, &newDescriptor}, {againstConfigFlag, oldConfigPath, &oldDescriptor}} {
			read, err := readDescriptorFile(d.path)
			if err != nil {
				fmt.Fprintf(stderr, "%s: --%s %v\n", profilesCheckName, d.flag, err)
				return false
			}
			*d.into = &read
		}
		return true
	}
	// A run with the store's tags holds each service a secret or a profile names to the registered
	// services of the configuration the file is deployed with, as the boot and the load hold them:
	// first the boot's own read of the file's requesters (readProfiles), which refuses its start.
	// So it reads the descriptors before the profiles' rules; a run without the tags reads them
	// after, where nothing it refuses depends on them.
	services := policy.Registered{FormOnly: true}
	if tags != nil && configured {
		if !readDescriptors() {
			return 1
		}
		services = policy.Registered{Services: newDescriptor.services}
		if err := now.CheckRequesters(services.Services); err != nil {
			fmt.Fprintf(stderr, "%s: %s: %v\n", profilesCheckName, path, err)
			return 1
		}
	}
	faults := proxyFaults(now, tags, services)
	if len(faults.refused) > 0 {
		for _, fault := range faults.refused {
			fmt.Fprintf(stderr, "%s: %s: %s\n", profilesCheckName, path, fault)
		}
		return 1
	}
	var old policy.Profiles
	oldName := "an empty profiles file, so every kind and profile reads as added"
	if compared {
		if old, err = readProfilesFile(againstPath, policy.DecodeProfiles); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", profilesCheckName, err)
			return 1
		}
		oldName = againstPath
	}
	if tags == nil && configured && !readDescriptors() {
		return 1
	}
	fmt.Fprintf(stdout, "%s: %s is valid: %s and %s\n", profilesCheckName, path, counted(len(now.Names()), "profile"), counted(len(now.Kinds()), "kind"))
	if namespaces := now.Namespaces(); len(namespaces) > 0 {
		fmt.Fprintf(stdout, "%s: %s declares the namespaces %s\n", profilesCheckName, path, strings.Join(namespaces, ", "))
	}
	if !upstreamGiven {
		for _, b := range rules.Names {
			if b.Inline != nil && b.Way == proxyrules.WayDPoP {
				fmt.Fprintf(stdout, "%s: %s binds %s; its tie to BROKER_PROXY_PRIVATE_UPSTREAM was not checked (no --%s)\n", profilesCheckName, b.Name, strings.Join(b.Inline.Hosts, " "), privateUpstreamFlag)
			}
		}
	}
	for _, addr := range unjudged {
		fmt.Fprintf(stdout, "%s: BROKER_PROXY_PRIVATE_UPSTREAM names %s, an address outside the private ranges, which a broker takes as a destination only inside its BROKER_AIRLOCK_CLUSTER_RANGES; it was not judged against the cluster ranges (no --%s)\n",
			profilesCheckName, addr, clusterRangesFlag)
	}
	for _, line := range faults.unchecked {
		fmt.Fprintf(stdout, "%s: %s; its tie to the registered services was not checked (no --%s)\n", profilesCheckName, line, configFlag)
	}
	for _, line := range faults.unknown {
		fmt.Fprintf(stdout, "%s: UNKNOWN: %s\n", profilesCheckName, line)
	}
	fmt.Fprintf(stdout, "%s: compared against %s\n", profilesCheckName, oldName)
	var configChanges []string
	if compared {
		configChanges = writeOrder(stdout, old, now, oldDescriptor, newDescriptor)
	}
	writeFileChanges(stdout, old, now)
	uncompared, kindsAlone := 0, 0
	if compared {
		uncompared, kindsAlone = writeWidens(stdout, old, now, tags, oldName, path)
	}
	var refusals []string
	if tags != nil {
		if leaving := writeServed(stdout, old, now, tags, oldName, path); len(leaving) > 0 {
			refusals = append(refusals, fmt.Sprintf("%s leaving the proxy: %s", counted(len(leaving), "name"), strings.Join(leaving, ", ")))
		}
	}
	if compared {
		refusals = append(refusals, orderFaults(old, now, oldName, configChanges)...)
	}
	if len(refusals) > 0 {
		for _, refusal := range refusals {
			fmt.Fprintf(stderr, "%s: %s: %s\n", profilesCheckName, path, refusal)
		}
		return 1
	}
	var unread []string
	if len(faults.unknown) > 0 {
		unread = append(unread, "the kind of "+eachOf(len(faults.unknown), "profile")+", its source's proxy tag")
	}
	if uncompared > 0 {
		unread = append(unread, "the allow or hosts of "+eachOf(uncompared, "name")+" against "+oldName)
	}
	if kindsAlone > 0 {
		unread = append(unread, "the names behind "+eachOf(kindsAlone, "kind")+" by their own proxy tag, compared as their kind alone")
	}
	if len(unread) > 0 {
		fmt.Fprintf(stderr, "%s: %s: UNKNOWN: not read (no --secrets-json): %s; nothing it read is refused\n", profilesCheckName, path, strings.Join(unread, ", and "))
	}
	// At an equal generation the configuration must be equal too, which only the two descriptors
	// show; at a greater generation any configuration may follow.
	configUnknown := compared && newDescriptor == nil && now.Generation() == old.Generation()
	if configUnknown {
		fmt.Fprintf(stderr, "%s: %s: UNKNOWN: %s, and the file's generation %d is %s's: an equal generation needs an equal configuration; nothing it read is refused\n",
			profilesCheckName, path, configNotCompared, now.Generation(), oldName)
	}
	if len(unread) > 0 || configUnknown {
		return exitUnknown
	}
	return 0
}

// oneFileArg parses args with flags and answers the one file they name, trimmed, with the file
// before, between or after the flags: flag.Parse stops at the first argument that is not a flag,
// so each file is taken out and what follows it is parsed again. A flag then works wherever it is
// written, and a second file is a usage error rather than an argument that is quietly ignored. It
// answers false, a usage error (exit 2), once the usage line is written: by Parse, after what it
// refused, or here for a file missing, blank or given twice.
func oneFileArg(flags *flag.FlagSet, args []string) (string, bool) {
	var files []string
	rest := args
	for {
		if err := flags.Parse(rest); err != nil {
			return "", false
		}
		if flags.NArg() == 0 {
			break
		}
		files = append(files, flags.Arg(0))
		rest = flags.Args()[1:]
	}
	if len(files) != 1 || strings.TrimSpace(files[0]) == "" {
		flags.Usage()
		return "", false
	}
	return strings.TrimSpace(files[0]), true
}

// writeOrder writes what orders the change, after the line naming the file it is compared
// against: the generation, old → new or unchanged, and the policy configuration, its digest
// unchanged or old → new and then each change (configurationChanges), or that it was not compared
// when no descriptors were given (oldConfig and newConfig nil). It answers those changes.
func writeOrder(out io.Writer, old, now policy.Profiles, oldConfig, newConfig *configDescriptor) []string {
	if was, is := old.Generation(), now.Generation(); was == is {
		fmt.Fprintf(out, "%s: generation %d, unchanged\n", profilesCheckName, is)
	} else {
		fmt.Fprintf(out, "%s: generation %d → %d\n", profilesCheckName, was, is)
	}
	if newConfig == nil {
		fmt.Fprintf(out, "%s: policy configuration not compared (no --%s and --%s)\n", profilesCheckName, configFlag, againstConfigFlag)
		return nil
	}
	if oldConfig.digest == newConfig.digest {
		fmt.Fprintf(out, "%s: policy configuration unchanged: %s\n", profilesCheckName, newConfig.digest)
		return nil
	}
	changes := configurationChanges(*oldConfig, *newConfig)
	fmt.Fprintf(out, "%s: policy configuration %s → %s\n", profilesCheckName, oldConfig.digest, newConfig.digest)
	for _, change := range changes {
		fmt.Fprintf(out, "%s: policy configuration: %s\n", profilesCheckName, change)
	}
	return changes
}

// orderFaults is why the change cannot activate after the file in force, oldName: a generation
// lower than the old file's, which never moves back, since a rollback restores earlier content at
// a greater generation; and, at an equal generation, a file whose bytes differ and a
// configuration that changed (configChanges, which only two compared descriptors give), naming
// each change (configurationChanges). One generation names one file and one configuration.
func orderFaults(old, now policy.Profiles, oldName string, configChanges []string) []string {
	was, is := old.Generation(), now.Generation()
	switch {
	case is < was:
		return []string{fmt.Sprintf("generation %d is lower than %s's generation %d: a generation never moves back, and a rollback restores earlier content at a greater generation", is, oldName, was)}
	case is > was:
		return nil
	}
	var faults []string
	if now.FileDigest() != old.FileDigest() {
		faults = append(faults, fmt.Sprintf("the file changed at %s's generation %d: a changed file needs a greater generation", oldName, was))
	}
	if len(configChanges) > 0 {
		faults = append(faults, fmt.Sprintf("the policy configuration changed at %s's generation %d: a changed configuration needs a greater generation: %s", oldName, was, strings.Join(configChanges, "; ")))
	}
	return faults
}

// eachOf is n things in words where each is meant: "1 profile", "each of 2 profiles".
func eachOf(n int, thing string) string {
	if n == 1 {
		return counted(n, thing)
	}
	return "each of " + counted(n, thing)
}

// exitUnknown is the exit status of a run that refuses nothing it read but could not read what the
// store's tags alone give: a profile's kind, a name's allow and hosts against the old file, or the
// names behind a kind by their own proxy tag. It is 3, not 1, which says the broker would refuse
// the file: a caller that cannot read the store (a pull-request job with no Secret Manager access)
// can accept 3 by its number and still fail on 1 and 2, and a gate that must know fails on it;
// with 1 for both, only the text tells them apart.
const exitUnknown = 3

// counted counts n things of a file in words, as the end-sessions subcommand counts the sessions
// it ended: "1 profile", "2 kinds", "2 entries".
func counted(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	if stem, ok := strings.CutSuffix(thing, "y"); ok {
		return fmt.Sprintf("%d %sies", n, stem)
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

// The words the report writes for a field the file leaves out, where a word other than the
// value's own says what the broker does.
const (
	// sourcesWord is a tier, requesters or maxGrant the profile takes from its source.
	sourcesWord = "the source's"
	// everyRepository is a github block with no repositories: its token reaches every repository
	// of the installation.
	everyRepository = "every repository the installation reaches"
	// noneWord is a block the profile does not have, a list that names nothing, a profile's proxy
	// key that names no kind as a string, a profile with no allow of its own, and a kind's
	// max_grant left out, which caps no secret's grant.
	noneWord = "none"
	// anyPath is an allow that is missing (nil), which allows any method and path
	// (proxyrules.allowOK).
	anyPath = "any method and path"
	// nothingWord is an allow that is present and empty, which allows nothing.
	nothingWord = "nothing"
)

// defaultPrefix is a kind's placeholder_prefix left out: its placeholders open with the default
// prefix.
var defaultPrefix = "the default, " + placeholder.Prefix

// reportField is one field of a kind or a profile as the report writes it, under the name the
// file's JSON gives it: a list, whose values each take a line of their own and are added and
// removed one at a time, or one text. joiner is what separates a list's values when the field is
// written as one text (" " where it is empty): ", " for allow rows, which hold spaces themselves.
type reportField struct {
	name   string
	list   bool
	items  []string
	text   string
	joiner string
}

// reportBlock is one block of a profile as the report writes it: its fields, nil when the profile
// has no such block.
type reportBlock struct {
	name   string
	fields []reportField
}

// entryReport is one kind or one profile as the report writes it: its own fields and then its
// blocks, each in the order the file's JSON gives them. A kind has no block.
type entryReport struct {
	fields []reportField
	blocks []reportBlock
}

// listField is a field of a list's values.
func listField(name string, items []string) reportField {
	return reportField{name: name, list: true, items: items}
}

// textField is a field of one text.
func textField(name, text string) reportField {
	return reportField{name: name, text: text}
}

// listOr is a list field, or the text absent when the file leaves the list out (nil).
func listOr(name string, items []string, absent string) reportField {
	if items == nil {
		return textField(name, absent)
	}
	return listField(name, items)
}

// allowField is an allow list as a field: one value per row (policy.RowWords), or, for the two
// lists that mean something other than what they list, absent for a missing list (a kind's allows
// any method and path; a profile's is no allow of its own) and nothing for an empty one.
func allowField(name string, rows []proxyrules.Allow, absent string) reportField {
	switch {
	case rows == nil:
		return textField(name, absent)
	case len(rows) == 0:
		return textField(name, nothingWord)
	}
	items := make([]string, len(rows))
	for i, row := range rows {
		items[i] = policy.RowWords(row)
	}
	return reportField{name: name, list: true, items: items, joiner: ", "}
}

// kindReport is every field of k as the report writes it, a field the file leaves out in the words
// that say what the broker does: the default header (proxyrules.Kind.HeaderNames), the default
// placeholder prefix, and no cap on a secret's grant.
func kindReport(k *proxyrules.Kind) *entryReport {
	return &entryReport{fields: []reportField{
		listField("hosts", k.Hosts),
		listField("headers", k.HeaderNames()),
		listField("variables", k.Variables),
		listField("ways", k.Ways),
		allowField("allow", k.Allow, anyPath),
		textField("placeholder_prefix", cmp.Or(k.PlaceholderPrefix, defaultPrefix)),
		textField("max_grant", cmp.Or(k.MaxGrant, noneWord)),
	}}
}

// profileReport is every field of p, a profile of profiles, as the report writes it, in
// policy.ParseProfiles' form, with normalized accounts and repositories and the value's
// default written out. Its proxy block is its
// dpop block, or, in an old file DecodeProfiles read, the proxy block the kinds replaced
// (policy.Profiles.LegacyProxy).
func profileReport(profiles policy.Profiles, p *policy.Profile) *entryReport {
	maxGrant := sourcesWord
	if p.MaxGrant != 0 {
		maxGrant = p.MaxGrant.String()
	}
	report := &entryReport{fields: []reportField{
		textField("source", p.Source),
		textField("tier", cmp.Or(p.Tier, sourcesWord)),
		listOr("requesters", p.Requesters, sourcesWord),
		textField("maxGrant", maxGrant),
		textField("proxy", cmp.Or(p.ProxyKind, noneWord)),
		allowField("allow", p.Allow, noneWord),
	}}
	github := reportBlock{name: "github"}
	if b := p.GitHub; b != nil {
		permissions := make([]string, 0, len(b.Permissions))
		for _, permission := range slices.Sorted(maps.Keys(b.Permissions)) {
			permissions = append(permissions, permission+" "+b.Permissions[permission])
		}
		repositories := listOr("github.repositories", b.Repositories, everyRepository)
		github.fields = []reportField{
			listField("github.accounts", b.Accounts),
			repositories,
			listField("github.permissions", permissions),
			textField("github.value", b.Value),
		}
	}
	google := reportBlock{name: "google"}
	if b := p.Google; b != nil {
		google.fields = []reportField{listField("google.scopes", b.Scopes)}
	}
	proxy := reportBlock{name: "proxy block"}
	if b := cmp.Or(p.Proxy, profiles.LegacyProxy(p.Name)); b != nil {
		proxy.fields = []reportField{
			listField("proxy.hosts", b.Hosts),
			listField("proxy.headers", proxyrules.Kind{Headers: b.Headers}.HeaderNames()),
			textField("proxy.allow", allowText(b.Allow)),
			textField("proxy.kind", shown(b.Kind)),
		}
	}
	report.blocks = []reportBlock{github, google, proxy}
	return report
}

// writeFileChanges writes the report: the kinds, then the profiles and then the namespaces, one
// line per fact, each part in name order and then each entry's fields in the file's order, so that
// two runs on the same pair of files write the same bytes and a reviewer can read two reports
// against each other. It writes one line saying so when the two files say the same thing.
//
// Where a file repeats a name, the entry read is the first one, as policy.Profiles.Lookup and
// proxyrules.Rules.Kind, and so the broker itself, read it. The new file is validated before this
// runs and a repeated name is a refusal there; only an old file can hold one. The kinds compared
// are those each file declares (declaredKinds); a proxy block of a file that declares none is
// compared as its profile's block.
func writeFileChanges(out io.Writer, old, now policy.Profiles) {
	kindOf := func(file policy.Profiles) func(string) *entryReport {
		rules := declaredKinds(file)
		return func(name string) *entryReport {
			if k := rules.Kind(name); k != nil {
				return kindReport(k)
			}
			return nil
		}
	}
	profileOf := func(file policy.Profiles) func(string) *entryReport {
		return func(name string) *entryReport {
			if p := file.Lookup(name); p != nil {
				return profileReport(file, p)
			}
			return nil
		}
	}
	// A namespace is a name and no fields, so it is added or removed and never changed.
	namespaceOf := func(file policy.Profiles) func(string) *entryReport {
		return func(name string) *entryReport {
			if _, held := slices.BinarySearch(file.Namespaces(), name); held {
				return &entryReport{}
			}
			return nil
		}
	}
	kinds := writeChanges(out, "kind", sortedUnion(kindNames(old), kindNames(now)), kindOf(old), kindOf(now))
	profiles := writeChanges(out, "profile", sortedUnion(old.Names(), now.Names()), profileOf(old), profileOf(now))
	namespaces := writeChanges(out, "namespace", sortedUnion(old.Namespaces(), now.Namespaces()), namespaceOf(old), namespaceOf(now))
	if !kinds && !profiles && !namespaces {
		fmt.Fprintf(out, "%s: nothing changed\n", profilesCheckName)
	}
}

// kindNames is the name of each kind file declares, in the file's order.
func kindNames(file policy.Profiles) []string {
	kinds := file.Kinds()
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = k.Name
	}
	return names
}

// declaredKinds is the kinds file declares, as rules to look a kind up in: never the kind of its
// own that a file of no kinds serves each proxy block behind (policy.Profiles.Kinds), which no tag
// and no proxy string can name, and which the report compares as the block it is.
func declaredKinds(file policy.Profiles) proxyrules.Rules {
	return proxyrules.Rules{Kinds: file.Kinds()}
}

// writeChanges writes what the entries of one part of the file, its kinds, its profiles or its
// namespaces, named subject in each line, have changed between the old file and the new one, over
// names, and reports whether it wrote anything. was and is answer an entry of a name in the old and
// the new file, nil for a name the file holds none of.
func writeChanges(out io.Writer, subject string, names []string, was, is func(string) *entryReport) bool {
	changed := false
	for _, name := range names {
		label := fmt.Sprintf("%s %q", subject, name)
		w, i := was(name), is(name)
		switch {
		case i == nil:
			fmt.Fprintf(out, "%s: removed\n", label)
			writeWholeEntry(out, label, w)
			changed = true
		case w == nil:
			fmt.Fprintf(out, "%s: added\n", label)
			writeWholeEntry(out, label, i)
			changed = true
		default:
			if writeEntryChanges(out, label, w, i) {
				changed = true
			}
		}
	}
	return changed
}

// writeWholeEntry writes every field of a kind or a profile added or removed, and each block it
// does not have as that block's none.
func writeWholeEntry(out io.Writer, label string, report *entryReport) {
	writeFields(out, label, report.fields)
	for _, block := range report.blocks {
		if block.fields == nil {
			fmt.Fprintf(out, "%s: %s %s\n", label, block.name, noneWord)
			continue
		}
		writeFields(out, label, block.fields)
	}
}

// writeFields writes each field whole: a list one line per value, or none when it names nothing,
// and a text on one line.
func writeFields(out io.Writer, label string, fields []reportField) {
	for _, field := range fields {
		if !field.list {
			fmt.Fprintf(out, "%s: %s %s\n", label, field.name, field.text)
			continue
		}
		if len(field.items) == 0 {
			fmt.Fprintf(out, "%s: %s %s\n", label, field.name, noneWord)
		}
		for _, item := range field.items {
			fmt.Fprintf(out, "%s: %s %s\n", label, field.name, item)
		}
	}
}

// writeEntryChanges writes what one kind or profile both files hold has changed, and reports
// whether it wrote anything: each field's change, and a block one file has and the other does not
// as that block added or removed, with each of its fields.
func writeEntryChanges(out io.Writer, label string, was, is *entryReport) bool {
	changed := false
	for i := range was.fields {
		if writeFieldChanges(out, label, was.fields[i], is.fields[i]) {
			changed = true
		}
	}
	for i, wasBlock := range was.blocks {
		isBlock := is.blocks[i]
		switch {
		case wasBlock.fields == nil && isBlock.fields == nil:
		case wasBlock.fields == nil:
			fmt.Fprintf(out, "%s: %s added\n", label, isBlock.name)
			writeFields(out, label, isBlock.fields)
			changed = true
		case isBlock.fields == nil:
			fmt.Fprintf(out, "%s: %s removed\n", label, wasBlock.name)
			writeFields(out, label, wasBlock.fields)
			changed = true
		default:
			for j := range wasBlock.fields {
				if writeFieldChanges(out, label, wasBlock.fields[j], isBlock.fields[j]) {
					changed = true
				}
			}
		}
	}
	return changed
}

// writeFieldChanges writes what one field has changed, and reports whether it wrote anything: for
// two lists one line for every value in exactly one of them, sorted, and otherwise the field's old
// text → its new one. The values are compared as policy.ParseProfiles answers them: a host and a
// header as the file spells them, since a change of case is a change to the file even where the
// airlock matches without regard to it, and a login lowercased, as GitHub compares it.
func writeFieldChanges(out io.Writer, label string, was, is reportField) bool {
	if was.list && is.list {
		changed := false
		for _, value := range sortedUnion(was.items, is.items) {
			switch {
			case !slices.Contains(was.items, value):
				fmt.Fprintf(out, "%s: %s %s added\n", label, is.name, value)
				changed = true
			case !slices.Contains(is.items, value):
				fmt.Fprintf(out, "%s: %s %s removed\n", label, is.name, value)
				changed = true
			}
		}
		return changed
	}
	if wasText, isText := fieldText(was), fieldText(is); wasText != isText {
		fmt.Fprintf(out, "%s: %s %s → %s\n", label, is.name, wasText, isText)
		return true
	}
	return false
}

// fieldText is a field as one text: a list's values joined by its joiner, or none when it names
// nothing.
func fieldText(field reportField) string {
	if !field.list {
		return field.text
	}
	if len(field.items) == 0 {
		return noneWord
	}
	return strings.Join(field.items, cmp.Or(field.joiner, " "))
}

// allowText reads an allow list as one text of the report, with the two lists that mean something
// other than what they list in words (proxyrules.allowOK: a missing list allows any method and
// path, an empty one allows nothing).
func allowText(allow []proxyrules.Allow) string {
	switch {
	case allow == nil:
		return anyPath
	case len(allow) == 0:
		return nothingWord
	}
	rows := make([]string, len(allow))
	for i, a := range allow {
		rows[i] = policy.RowWords(a)
	}
	return strings.Join(rows, ", ")
}

// shown writes an empty field as a pair of quotes, so that a line of the report never ends in a
// blank where a reader cannot tell an empty value from a missing word.
func shown(value string) string {
	if value == "" {
		return `""`
	}
	return value
}

// sortedUnion is every value in any of lists, once each, sorted.
func sortedUnion(lists ...[]string) []string {
	values := map[string]struct{}{}
	for _, list := range lists {
		for _, v := range list {
			values[v] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(values))
}

// behind says whether a name is behind Cipher's proxy under one file (servingOf).
type behind int

const (
	// notBehind is a name the file puts behind no proxy block, kind or dpop block.
	notBehind behind = iota
	// behindProxy is a name behind one of them.
	behindProxy
	// behindUnread is a name whose kind would be a source's proxy tag, which only --secrets-json
	// reads.
	behindUnread
)

// serving is how a name is served under one file: whether it is behind the proxy and in words how
// (or why not, or why that is not known); the allow its requests are held to, its profile's own
// where it has one, else its kind's or its block's; and the hosts its credential reaches, its
// kind's or its block's, or, where every row of its profile's allow names a host, those hosts
// alone, since a row with a host allows a request to that host alone. allowKnown and hostsKnown are
// false where they are its kind's and its kind is a tag no one read.
type serving struct {
	state      behind
	how        string
	allow      []proxyrules.Allow
	allowKnown bool
	hosts      []string
	hostsKnown bool
}

// servingOf is how file serves name, as the policy load would serve it, with the store's tags
// where --secrets-json gave them (tags, nil for none):
//
//   - a profile with a proxy block, which an old file holds (policy.Profiles.LegacyProxy), or
//     with a dpop block, is behind that block;
//   - another profile is behind the kind its source's proxy tag names, or else the kind its proxy
//     string names (policy.ProfileKind); behind none when neither names one or the kind is no kind
//     of the file; and unread when it has no proxy string and the tags were not read, unless the
//     file declares no kind at all (policy.Profiles.Kinds), which no tag can name;
//   - a name no profile holds is its stored secret's by its own name, behind the kind its own
//     proxy tag names; but not served by its own name at all when profiles of other names use it
//     as their source (policy.Profiles.Of), and behind nothing when the list holds no such secret.
func servingOf(file policy.Profiles, name string, tags *storeTags) serving {
	rules := declaredKinds(file)
	declares := len(file.Kinds()) > 0
	byKind := func(s serving, kindName, via string) serving {
		k := rules.Kind(kindName)
		if k == nil {
			return serving{state: notBehind, how: fmt.Sprintf("%s names the kind %s, which the file does not declare", via, kindName)}
		}
		s.state, s.how = behindProxy, fmt.Sprintf("behind the kind %s, by %s", k.Name, via)
		if !s.allowKnown {
			s.allow, s.allowKnown = k.Allow, true
		}
		if !s.hostsKnown {
			s.hosts, s.hostsKnown = k.Hosts, true
		}
		return s
	}
	if p := file.Lookup(name); p != nil {
		if b := cmp.Or(file.LegacyProxy(name), p.Proxy); b != nil {
			words := "its proxy block"
			if b.Kind == policy.ProxyBlockKindDPoP {
				words = "its dpop block"
			}
			return serving{state: behindProxy, how: "behind " + words, allow: b.Allow, allowKnown: true, hosts: b.Hosts, hostsKnown: true}
		}
		s := serving{allow: p.Allow, allowKnown: p.Allow != nil}
		s.hosts, s.hostsKnown = proxyrules.AllowHosts(p.Allow)
		var tag string
		if tags != nil {
			tag = tags.proxy(p.Source)
		}
		via := "its proxy string"
		if tag != "" {
			via = fmt.Sprintf("its source %s's %s tag", p.Source, policy.TagProxy)
		}
		switch kind := policy.ProfileKind(p, tag); {
		case kind != "":
			return byKind(s, kind, via)
		case !declares:
			return serving{state: notBehind, how: "the profile has no proxy block, and the file declares no kind"}
		case tags == nil:
			s.state, s.how = behindUnread, fmt.Sprintf("its kind is its source %s's %s tag, which only --secrets-json reads", p.Source, policy.TagProxy)
			return s
		}
		return serving{state: notBehind, how: fmt.Sprintf("the profile names no kind, and its source %s carries no %s tag", p.Source, policy.TagProxy)}
	}
	if of := file.Of(name); len(of) > 0 {
		return serving{state: notBehind, how: "no profile holds the name, and its stored secret is served only as the profiles " + strings.Join(of, ", ")}
	}
	switch {
	case !declares:
		return serving{state: notBehind, how: "no profile holds the name, and the file declares no kind"}
	case tags == nil:
		return serving{state: behindUnread, how: fmt.Sprintf("no profile holds the name, and its stored secret is behind a kind only by its own %s tag, which only --secrets-json reads", policy.TagProxy)}
	case !tags.stored(name):
		return serving{state: notBehind, how: "no profile holds the name, and --secrets-json lists no secret of it"}
	case tags.proxy(name) == "":
		return serving{state: notBehind, how: fmt.Sprintf("no profile holds the name, and its stored secret carries no %s tag", policy.TagProxy)}
	}
	return byKind(serving{}, tags.proxy(name), fmt.Sprintf("its own %s tag", policy.TagProxy))
}

// writeWidens writes, for each name behind the proxy under both files, each row of its allow under
// the new file (newName) that its allow under the old one (oldName) does not cover (widenedRows),
// as `widens "<name>": <row>`; then each host it reaches under the new file that it did not under
// the old one (addedHosts), as `hosts "<name>": <host> added`. A name whose allow or hosts are a
// kind that a source's proxy tag names on one side, with no tags read, gets a line saying it was
// not compared and why; where that is so on both sides, the names are counted on one line.
//
// With no tags read it cannot name a stored secret behind a kind by its own proxy tag, whose
// allow and hosts are its kind's, so it compares each kind both files declare directly instead,
// as `widens kind "<kind>": <row>` and `hosts kind "<kind>": <host> added`, and counts each such
// kind as unknown. With the tags each such secret is a name, compared as the others are.
//
// It writes "widens: none" when no row widens and nothing went uncompared, and "widens: none
// among what was compared" when no row widens of what it compared. It answers how many names it
// could not compare and how many kinds it compared in place of the names behind them, each an
// unknown of the run.
func writeWidens(out io.Writer, old, now policy.Profiles, tags *storeTags, oldName, newName string) (names, kinds int) {
	var stored []string
	if tags != nil {
		stored = tags.names()
	}
	var widened, hosts, notes []string
	found, notCompared, unread, hostsUnread := 0, 0, 0, 0
	for _, name := range sortedUnion(old.Names(), now.Names(), stored) {
		was, is := servingOf(old, name, tags), servingOf(now, name, tags)
		if was.state == notBehind || is.state == notBehind {
			continue
		}
		if was.state == behindUnread && is.state == behindUnread && !(was.allowKnown && is.allowKnown) {
			unread++
			continue
		}
		if !was.allowKnown || !is.allowKnown {
			widened = append(widened, fmt.Sprintf("widens %q: not compared: %s", name, unreadWords(was, is, oldName, newName)))
			notCompared++
			continue
		}
		for _, row := range widenedRows(was.allow, is.allow) {
			widened = append(widened, fmt.Sprintf("widens %q: %s", name, row))
			found++
		}
		if !was.hostsKnown || !is.hostsKnown {
			hosts = append(hosts, fmt.Sprintf("hosts %q: not compared: %s", name, unreadWords(was, is, oldName, newName)))
			hostsUnread++
			continue
		}
		for _, host := range addedHosts(was.hosts, is.hosts) {
			hosts = append(hosts, fmt.Sprintf("hosts %q: %s added", name, host))
		}
	}
	if tags == nil {
		oldRules, nowRules := declaredKinds(old), declaredKinds(now)
		for _, name := range sortedUnion(kindNames(now)) {
			was := oldRules.Kind(name)
			if was == nil {
				continue
			}
			is := nowRules.Kind(name)
			kinds++
			for _, row := range widenedRows(was.Allow, is.Allow) {
				widened = append(widened, fmt.Sprintf("widens kind %q: %s", name, row))
				found++
			}
			for _, host := range addedHosts(was.Hosts, is.Hosts) {
				hosts = append(hosts, fmt.Sprintf("hosts kind %q: %s added", name, host))
			}
		}
	}
	if unread > 0 {
		notes = append(notes, fmt.Sprintf("%s: %s may be behind a kind by a source's %s tag under both files, which only --secrets-json reads, so their allow and hosts were not compared", profilesCheckName, counted(unread, "name"), policy.TagProxy))
	}
	if kinds > 0 {
		notes = append(notes, fmt.Sprintf("%s: the kinds both files declare were compared on their own (%s): a stored secret behind one by its own %s tag, which only --secrets-json reads, takes that kind's allow and hosts, and none was named", profilesCheckName, counted(kinds, "kind"), policy.TagProxy))
	}
	switch {
	case found > 0:
	case notCompared+unread+kinds == 0:
		fmt.Fprintln(out, "widens: none")
	default:
		fmt.Fprintln(out, "widens: none among what was compared")
	}
	for _, line := range slices.Concat(widened, hosts, notes) {
		fmt.Fprintln(out, line)
	}
	return unread + notCompared + hostsUnread, kinds
}

// widenedRows is each row of the allow is that the allow was does not cover (proxyrules.Covers),
// in the words of a row (policy.RowWords); a missing allow is "any method and path", which only a
// missing allow covers.
func widenedRows(was, is []proxyrules.Allow) []string {
	if is == nil {
		if was == nil {
			return nil
		}
		return []string{anyPath}
	}
	var rows []string
	for _, row := range proxyrules.Outside(was, is) {
		rows = append(rows, policy.RowWords(row))
	}
	return rows
}

// addedHosts is each host of is that no host of was binds (proxyrules.HostBound), in is's order.
func addedHosts(was, is []string) []string {
	var added []string
	for _, host := range is {
		if !proxyrules.HostBound(was, host) {
			added = append(added, host)
		}
	}
	return added
}

// unreadWords is why a name's allow or hosts were not compared: the file, or the files, under
// which they are a kind no tag read gave, and why.
func unreadWords(was, is serving, oldName, newName string) string {
	var why []string
	if was.state == behindUnread {
		why = append(why, fmt.Sprintf("under %s %s", oldName, was.how))
	}
	if is.state == behindUnread {
		why = append(why, fmt.Sprintf("under %s %s", newName, is.how))
	}
	return strings.Join(why, "; ")
}

// writeServed writes, for a run with --secrets-json, each secret's proxy and proxy-narrowed tags
// as the list gives them, then each name behind the proxy under the old file (oldName) and how the
// new file (newName) serves it (servingOf), and answers the names that leave the proxy: behind it
// under the old file and behind nothing under the new one, which the release would then hand to an
// approved command as a value, or not serve at all.
func writeServed(out io.Writer, old, now policy.Profiles, tags *storeTags, oldName, newName string) []string {
	read := counted(len(tags.secrets), "agent secret")
	if tags.skipped > 0 {
		read += fmt.Sprintf(" (%s of no agent secret not read)", counted(tags.skipped, "entry"))
	}
	fmt.Fprintf(out, "%s: tags read from %s: %s\n", profilesCheckName, tags.path, read)
	for _, name := range tags.names() {
		for _, tag := range []string{policy.TagProxy, policy.TagProxyNarrowed} {
			if value, tagged := tags.secrets[name][tag]; tagged {
				fmt.Fprintf(out, "secret %q: %s %s\n", name, tag, shown(value))
			}
		}
	}
	var served []string
	for _, name := range sortedUnion(old.Names(), tags.names()) {
		if servingOf(old, name, tags).state == behindProxy {
			served = append(served, name)
		}
	}
	if len(served) == 0 {
		fmt.Fprintf(out, "%s: no name is behind the proxy under %s, so none can leave it\n", profilesCheckName, oldName)
		return nil
	}
	fmt.Fprintf(out, "%s: %s behind the proxy under %s, each under %s:\n", profilesCheckName, counted(len(served), "name"), oldName, newName)
	var leaving []string
	for _, name := range served {
		is := servingOf(now, name, tags)
		if is.state == behindProxy {
			fmt.Fprintf(out, "served %q: %s\n", name, is.how)
			continue
		}
		fmt.Fprintf(out, "served %q: leaves the proxy: %s\n", name, is.how)
		leaving = append(leaving, name)
	}
	if len(leaving) == 0 {
		fmt.Fprintf(out, "%s: no name leaves the proxy\n", profilesCheckName)
	} else {
		fmt.Fprintf(out, "%s: %s leaving the proxy\n", profilesCheckName, counted(len(leaving), "name"))
	}
	return leaving
}
