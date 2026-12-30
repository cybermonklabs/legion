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

const (
	profilesCommand      = "profiles"
	profilesCheckCommand = "check"
)

const profilesCheckForm = profilesCommand + " " + profilesCheckCommand + " <file> [--against <old file>] [--secrets-json <file>] [--private-upstream '<host>=<url> ...' [--cluster-ranges <CIDR prefixes>]] [--" +
	configFlag + " <descriptor> --" + againstConfigFlag + " <old descriptor>]"

const profilesCheckUsage = "broker: usage: broker " + profilesCheckForm + ", one profiles file and nothing else"

const profilesCheckName = profilesCommand + " " + profilesCheckCommand

const privateUpstreamFlag = "private-upstream"

const clusterRangesFlag = "cluster-ranges"

// mintSourcesMember is the descriptor member that holds BROKER_SERVICE_ACCOUNT_MINT_SOURCES.
const mintSourcesMember = "service_account_mint_sources"

const (
	configFlag        = "config"
	againstConfigFlag = "against-config"
)

const configNotCompared = "the policy configuration was not compared (no --" + configFlag + " and --" + againstConfigFlag + ")"

const removedAirlockCheckCommand = "airlock-check"

func runProfilesCheck(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+profilesCheckName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, profilesCheckUsage) }
	against := flags.String("against", "", "the profiles file in force now, the one the report is made against")
	secretsJSON := flags.String("secrets-json", "", "the agent secrets, their annotations and the expireTime of one scheduled for deletion, as gcloud secrets list --format='json(name,annotations,expireTime)' prints them: the policy load's rules read each secret's owner, type (or the older kind), max-grant, default-grant, proxy-narrowed and proxy tags, and a secret with an expireTime is not read, as the load's list leaves it out")
	upstreamFlag := flags.String(privateUpstreamFlag, "", "the <host>=<url> entries the broker's BROKER_PROXY_PRIVATE_UPSTREAM holds, against which the dpop blocks' hosts and each destination's address are checked")
	clusterRanges := flags.String(clusterRangesFlag, "", "the value BROKER_AIRLOCK_CLUSTER_RANGES gives the broker, comma-separated CIDR prefixes, against which each destination's address is checked")
	newConfig := flags.String(configFlag, "", "the line `policy-config descriptor` prints for the configuration the file is deployed with, computed with the image that deploys it")
	oldConfig := flags.String(againstConfigFlag, "", "the line `policy-config descriptor` prints for the configuration in force beside the --against file, computed with the image that runs it")
	path, ok := oneFileArg(flags, args)
	if !ok {
		return 2
	}
	againstPath := strings.TrimSpace(*against)
	compared := againstPath != ""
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
	if err != nil && (strings.Contains(err.Error(), `"profiles" is written more than once`) ||
		strings.Contains(err.Error(), `proxy derives kind "eqxample", which the file already declares`)) {
		now, err = readProfilesFile(path, policy.DecodeProfiles)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", profilesCheckName, err)
		return 1
	}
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
	var old policy.Profiles
	oldName := "an empty profiles file, so every kind and profile reads as added"
	var newDescriptor, oldDescriptor *configDescriptor
	if compared {
		if old, err = readProfilesFile(againstPath, policy.DecodeProfiles); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", profilesCheckName, err)
			return 1
		}
		oldName = againstPath
	}
	if configured {
		for _, d := range []struct {
			flag, path string
			into       **configDescriptor
		}{{configFlag, newConfigPath, &newDescriptor}, {againstConfigFlag, oldConfigPath, &oldDescriptor}} {
			read, err := readDescriptorFile(d.path)
			if err != nil {
				fmt.Fprintf(stderr, "%s: --%s %v\n", profilesCheckName, d.flag, err)
				return 1
			}
			*d.into = &read
		}
	}
	var configuration *policy.Configuration
	if newDescriptor != nil {
		configuration = &newDescriptor.configuration
	}
	refused, unknown := proxyFaults(now, tags, configuration)
	if len(refused) > 0 {
		for _, fault := range refused {
			fmt.Fprintf(stderr, "%s: %s: %s\n", profilesCheckName, path, fault)
		}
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
	// The minting sources are a member of the descriptor from the version that added them: a
	// --config descriptor of an earlier version, like no --config, gives none to check.
	if _, given := newDescriptor.input(mintSourcesMember); tags != nil && !given {
		for _, name := range tags.names() {
			if policy.TagsProtectAccount(tags.secrets[name]) {
				fmt.Fprintf(stdout, "%s: secret %q carries one-live-token; whether BROKER_SERVICE_ACCOUNT_MINT_SOURCES names its account as a minting source was not checked (no --%s descriptor that holds %s)\n", profilesCheckName, name, configFlag, mintSourcesMember)
			}
		}
	}
	for _, addr := range unjudged {
		fmt.Fprintf(stdout, "%s: BROKER_PROXY_PRIVATE_UPSTREAM names %s, an address outside the private ranges, which a broker takes as a destination only inside its BROKER_AIRLOCK_CLUSTER_RANGES; it was not judged against the cluster ranges (no --%s)\n",
			profilesCheckName, addr, clusterRangesFlag)
	}
	for _, line := range unknown {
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
	if len(unknown) > 0 {
		unread = append(unread, "the kind of "+eachOf(len(unknown), "profile")+", its source's proxy tag")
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
	configUnknown := compared && newDescriptor == nil && now.Generation() == old.Generation()
	if configUnknown {
		fmt.Fprintf(stderr, "%s: %s: UNKNOWN: %s, and the file's generation %d is %s's: an equal generation needs an equal configuration; nothing it read is refused\n",
			profilesCheckName, path, configNotCompared, now.Generation(), oldName)
	}
	accountBindingsUnchecked := false
	if tags != nil && newDescriptor == nil {
		for _, name := range tags.names() {
			if !policy.TagsProtectAccount(tags.secrets[name]) {
				continue
			}
			fmt.Fprintf(stderr, "%s: %s: UNKNOWN: secret %q carries one-live-token. BROKER_SERVICE_ACCOUNT_SECRETS bindings and account aliases were not checked\n", profilesCheckName, path, name)
			accountBindingsUnchecked = true
		}
	}
	if len(unread) > 0 || configUnknown || accountBindingsUnchecked {
		return exitUnknown
	}
	return 0
}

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

func eachOf(n int, thing string) string {
	if n == 1 {
		return counted(n, thing)
	}
	return "each of " + counted(n, thing)
}

const exitUnknown = 3

func counted(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	if stem, ok := strings.CutSuffix(thing, "y"); ok {
		return fmt.Sprintf("%d %sies", n, stem)
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

const (
	sourcesWord     = "the source's"
	everyRepository = "every repository the installation reaches"
	noneWord        = "none"
	anyPath         = "any method and path"
	nothingWord     = "nothing"
)

var defaultPrefix = "the default, " + placeholder.Prefix

type reportField struct {
	name   string
	list   bool
	items  []string
	text   string
	joiner string
}

type reportBlock struct {
	name   string
	fields []reportField
}

type entryReport struct {
	fields []reportField
	blocks []reportBlock
}

func listField(name string, items []string) reportField {
	return reportField{name: name, list: true, items: items}
}

func textField(name, text string) reportField {
	return reportField{name: name, text: text}
}

func listOr(name string, items []string, absent string) reportField {
	if items == nil {
		return textField(name, absent)
	}
	return listField(name, items)
}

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

func profileReport(profiles policy.Profiles, p *policy.Profile) *entryReport {
	maxGrant := sourcesWord
	if p.MaxGrant != 0 {
		maxGrant = p.MaxGrant.String()
	}
	report := &entryReport{fields: []reportField{
		textField("source", p.Source),
		textField("loginAlias", loginAliasWord(p)),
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

func loginAliasWord(p *policy.Profile) string {
	switch {
	case p.ReplacesSourceName:
		return "yes, in place of its source's name"
	case p.LoginAlias:
		return "yes"
	}
	return "no"
}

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

func kindNames(file policy.Profiles) []string {
	kinds := file.Kinds()
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = k.Name
	}
	return names
}

func declaredKinds(file policy.Profiles) proxyrules.Rules {
	return proxyrules.Rules{Kinds: file.Kinds()}
}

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

func fieldText(field reportField) string {
	if !field.list {
		return field.text
	}
	if len(field.items) == 0 {
		return noneWord
	}
	return strings.Join(field.items, cmp.Or(field.joiner, " "))
}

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

func shown(value string) string {
	if value == "" {
		return `""`
	}
	return value
}

func sortedUnion(lists ...[]string) []string {
	values := map[string]struct{}{}
	for _, list := range lists {
		for _, v := range list {
			values[v] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(values))
}

type behind int

const (
	notBehind behind = iota
	behindProxy
	behindUnread
)

type serving struct {
	state      behind
	how        string
	allow      []proxyrules.Allow
	allowKnown bool
	hosts      []string
	hostsKnown bool
}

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
			scope := serving{state: behindProxy, how: "behind its proxy block", allow: b.Allow, allowKnown: true, hosts: b.Hosts, hostsKnown: true}
			if b.Kind == policy.ProxyBlockKindDPoP {
				scope.how = "behind its dpop block"
				return scope
			}
			if p.Allow != nil {
				scope.allow = p.Allow
				if hosts, narrowed := proxyrules.AllowHosts(p.Allow); narrowed {
					scope.hosts = hosts
				}
			}
			return scope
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
	if file.ReplacesSource(name) {
		return serving{state: notBehind, how: "no profile holds the name, and its stored secret is served only as the profiles " + strings.Join(file.Of(name), ", ")}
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

func addedHosts(was, is []string) []string {
	var added []string
	for _, host := range is {
		if !proxyrules.HostBound(was, host) {
			added = append(added, host)
		}
	}
	return added
}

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
