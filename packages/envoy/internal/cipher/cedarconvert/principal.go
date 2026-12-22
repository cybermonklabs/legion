package cedarconvert

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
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

func decisions(s policy.Secret) []decisionCondition {
	var ownerTest string
	auto := decisionCondition{index: "1", condition: automaticDecision}
	if s.Owner != policy.OwnerShared {
		typ, id := principalEntity(s.Owner)
		ownerTest = "principal in " + entity(typ, id)
		auto.condition += " && " + ownerTest
	}
	if isService(s.Owner) {
		return []decisionCondition{auto}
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

func useCondition(d decisionCondition, s policy.Secret, row policyrev.CredentialRow, selection bool) (term, annotations string) {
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
	if !selection && s.MaxGrant != 0 {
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

func (c *conversion) addUse(row policyrev.CredentialRow, s policy.Secret, rules, fallback proxyrules.Rules) error {
	profile := s.Profile
	prefix := "converted/" + row.Name
	form := "resource == " + entity("Profile", profile.Name)
	profileFloor := floorLimit(s.Tier, s.Admin)
	sourceFloor := floorLimit(row.Attributes.Tier, row.Attributes.Admin)
	ownFloor := profileFloor != "" && profileFloor != sourceFloor && !isService(s.Owner)
	if ownFloor {
		c.addPolicy(prefix+"/floor/"+profile.Name, "forbid", row.Name, statement("forbid", "principal", "use", form, "", "", profileFloor))
	}
	target, permissions, err := selectionTarget(s, rules, fallback)
	if err != nil {
		return fmt.Errorf("profile %s: %w", profile.Name, err)
	}
	for _, d := range decisions(s) {
		condition, annotations := useCondition(d, s, row, false)
		c.addPolicy(prefix+"/use/"+profile.Name+"/"+d.index, "permit", row.Name, annotations+statement("permit", "principal", "use", form, condition, "", ""))
		// The principal-only view omits forbids. Do not give it an
		// automatic permit on behalf of a profile that needs approval.
		if target == "" || (profileFloor != "" && !isService(s.Owner) && d.index == "1") {
			continue
		}
		if d.judge {
			if s.Owner == policy.OwnerShared && profileFloor == "" {
				continue
			}
			d.condition += " && !context.withheld"
		}
		condition, annotations = useCondition(d, s, row, true)
		annotations += `@githubPermissions(` + strconv.Quote(permissions) + ")\n"
		c.addPolicy(prefix+"/select/"+profile.Name+"/"+d.index, "permit", row.Name, annotations+statement("permit", "principal", "use", "resource == "+entity("Credential", row.Name), condition, target, ""))
	}
	return nil
}
