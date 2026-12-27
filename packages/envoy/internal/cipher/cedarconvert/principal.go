package cedarconvert

import (
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

const (
	personDecision    = `context.decision == "person"`
	judgeOrPerson     = `context.decision == "judge" || ` + personDecision
	automaticDecision = `context.decision == "automatic"`
	projectCondition  = `(resource.projectState == "none" || resource.projectState == "public" || (resource.projectState == "private" && principal.projects.contains(resource.project)))`
)

func isService(owner string) bool {
	return owner != policy.OwnerShared && !policy.ValidPersonOwner(owner) && !policy.ValidGroupOwner(owner)
}

func ownerScope(owner string) string {
	if group, ok := record.GroupOf(owner); ok {
		return "principal in " + entity("Group", group)
	}
	return "principal in " + entity("Person", owner)
}

func principalEntity(entry string) (string, string) {
	if group, ok := record.GroupOf(entry); ok {
		return "Group", group
	}
	if policy.ValidPersonOwner(entry) {
		return "Person", entry
	}
	return "Service", entry
}

func requesters(entries []string) string {
	var persons, groups, services []string
	for _, entry := range entries {
		kind, id := principalEntity(entry)
		switch kind {
		case "Person":
			persons = append(persons, entity(kind, id))
		case "Group":
			groups = append(groups, entity(kind, id))
		case "Service":
			services = append(services, entity(kind, id))
		}
	}
	var terms []string
	for _, members := range [][]string{persons, groups, services} {
		if len(members) != 0 {
			terms = append(terms, "principal in ["+strings.Join(members, ", ")+"]")
		}
	}
	return disjunction(terms)
}

func floorLimit(tier string, admin bool) string {
	if admin {
		return personDecision
	}
	if tier == policy.TierHuman {
		return judgeOrPerson
	}
	return ""
}

type decisionCondition struct {
	index     string
	condition string
	judge     bool
}

const automaticDecisionIndex = "1"

func decisions(s policy.Secret) []decisionCondition {
	var ownerTest string
	auto := decisionCondition{index: automaticDecisionIndex, condition: automaticDecision}
	if isService(s.Owner) {
		return []decisionCondition{auto}
	}
	if s.Owner != policy.OwnerShared {
		ownerTest = ownerScope(s.Owner)
		auto.condition += " && " + ownerTest
	}
	person := decisionCondition{index: "3", condition: personDecision}
	judge := decisionCondition{index: "2", condition: `context.decision == "judge"`, judge: true}
	if floorLimit(s.Tier, s.Admin) == "" {
		approval := "context.withheld"
		if ownerTest != "" {
			approval = "(!(" + ownerTest + ") || context.withheld)"
		}
		person.condition += " && " + approval
		// Create applies the judge's time bound before the settlement path
		// determines that only the person can approve a withheld request.
		judge.condition += " && " + approval
	}
	if s.Judge == 0 || s.PersonApprovesEveryRelease() {
		return []decisionCondition{auto, person}
	}
	return []decisionCondition{auto, judge, person}
}

func useCondition(d decisionCondition, s policy.Secret, row policyrev.CredentialRow) (term, annotations string) {
	terms := []string{d.condition}
	if list := requesters(strings.Fields(s.Requesters)); list != "" {
		terms = append(terms, list)
	}
	terms = append(terms, projectCondition)
	switch {
	case (s.Proxy != "") == row.Attributes.Proxied:
		terms = append(terms, `!(resource.projectChannels != "" && !resource.proxied && principal.listsPrivate)`)
	case s.Proxy == "":
		terms = append(terms, `!(resource.projectChannels != "" && principal.listsPrivate)`)
	}
	if s.MaxGrant != 0 {
		cap := strconv.FormatInt(int64(s.MaxGrant/time.Second), 10) + "s"
		terms = append(terms, `(!context.session && context.lifetime <= duration(`+strconv.Quote(cap)+`))`)
		annotations = `@maxGrant(` + strconv.Quote(cap) + ")\n"
	}
	if d.judge {
		seconds := strconv.FormatUint(uint64(s.Judge), 10)
		terms = append(terms, `context.lifetime <= duration(`+strconv.Quote(seconds+"s")+`)`)
		annotations += `@judgeSeconds(` + strconv.Quote(seconds) + ")\n"
	}
	return strings.Join(terms, " && "), annotations
}

func (c *conversion) addUse(row policyrev.CredentialRow, s policy.Secret) {
	profile := s.Profile
	prefix := "converted/" + row.Name
	form := "resource == " + entity("Profile", profile.Name)
	profileFloor := floorLimit(s.Tier, s.Admin)
	sourceFloor := floorLimit(row.Attributes.Tier, row.Attributes.Admin)
	ownFloor := profileFloor != "" && profileFloor != sourceFloor && !isService(s.Owner)
	if ownFloor {
		c.addPolicy(prefix+"/floor/"+profile.Name, "forbid", row.Name, statement("forbid", "principal", "use", form, "", "", profileFloor))
	}
	// A person or a group approves for others, so the rule of an App one owns is everybody's. A
	// service approves for nobody, so its rule is its own: the scope says so, apart from the
	// condition's list of who may ask, and a denial can name the one or the other.
	whose := "principal"
	if isService(s.Owner) {
		whose = "principal in " + entity("Service", s.Owner)
	}
	for _, d := range decisions(s) {
		condition, annotations := useCondition(d, s, row)
		c.addPolicy(prefix+"/use/"+profile.Name+"/"+d.index, "permit", row.Name, annotations+statement("permit", whose, "use", form, condition, "", ""))
	}
}
