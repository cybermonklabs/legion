package ciphertoken

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type tokenShape int

const (
	shapeNotASession tokenShape = iota
	shapeOrdinary
	shapeReadOnly
	shapeResults
	shapeApproveOnly
	shapeDelegated
	// shapeDeploys is the token a deploy entry mints (BROKER_EXCHANGE_DEPLOY_WORKFLOWS): the
	// project scope deploys, the scope exactly the one word deploys, a service, and no person,
	// projects, cut or run. A verifier accepts it only under Options.ServesDeploys.
	shapeDeploys
)

func shapeOf(answer Introspection) (tokenShape, *oauthwire.Run) {
	if answer.ProjectScope == ProjectScopeDelegated {
		if delegatedToken(answer) {
			return shapeDelegated, nil
		}
		return shapeNotASession, nil
	}
	if answer.CI != nil && answer.ProjectScope != ProjectScopeResults {
		return shapeNotASession, nil
	}
	if shape, holds := approveShapeOf(answer); holds {
		return shape, nil
	}
	reads, persons, results, deploys, other := 0, 0, 0, 0, false
	for word := range strings.FieldsSeq(answer.Scope) {
		switch word {
		case ScopeRead:
			reads++
		case oauthwire.ScopePerson:
			persons++
		case ScopeResults:
			results++
		case ScopeDeploys:
			deploys++
		default:
			other = true
		}
	}
	read := reads > 0
	scoped := read || persons > 0 || results > 0 || deploys > 0 || other
	limited := results > 0 || deploys > 0
	readAlone := reads == 1 && persons == 0 && results == 0 && deploys == 0 && !other
	readPerson := reads == 1 && persons == 1 && results == 0 && deploys == 0 && !other
	resultsAlone := results == 1 && reads == 0 && persons == 0 && deploys == 0 && !other
	deploysAlone := deploys == 1 && reads == 0 && persons == 0 && results == 0 && !other
	switch answer.ProjectScope {
	case ProjectScopeNamed:
		if read || limited || answer.AsOf != "" || (answer.Person == "" && scoped) {
			return shapeNotASession, nil
		}
		return shapeOrdinary, nil
	case ProjectScopePerson:
		if read || limited || answer.AsOf != "" {
			return shapeNotASession, nil
		}
		return shapeOrdinary, nil
	case oauthwire.ProjectScopeConsented:
		if consentedToken(answer) {
			return shapeOrdinary, nil
		}
	case ProjectScopePublic:
		if !scoped && answer.AsOf == "" && answer.Person == "" && answer.Service != "" {
			return shapeOrdinary, nil
		}
	case ProjectScopeNone:
		if readAlone && answer.AsOf == "" && answer.Person == "" && len(answer.Projects) == 0 && answer.Service != "" {
			return shapeReadOnly, nil
		}
	case oauthwire.ProjectScopeReadNone:
		if readAlone && answer.Person == "" && len(answer.Projects) == 0 && answer.Service != "" {
			return shapeReadOnly, nil
		}
	case oauthwire.ProjectScopeReadNamed:
		if readAlone {
			return shapeReadOnly, nil
		}
	case oauthwire.ProjectScopeReadPerson:
		if readAlone || (readPerson && answer.Person != "") {
			return shapeReadOnly, nil
		}
	case ProjectScopeResults:
		if resultsAlone && answer.AsOf == "" && answer.Person != "" && len(answer.Projects) == 1 && answer.Service == "" && answer.CI != nil {
			if run, err := oauthwire.ParseCIRun(*answer.CI); err == nil {
				return shapeResults, &run
			}
		}
	case ProjectScopeDeploys:
		if deploysAlone && answer.AsOf == "" && answer.Person == "" && answer.Service != "" && len(answer.Projects) == 0 &&
			answer.Subject == "" && answer.Act == nil {
			return shapeDeploys, nil
		}
	}
	return shapeNotASession, nil
}

func approveShapeOf(answer Introspection) (tokenShape, bool) {
	approves, persons, other := 0, 0, false
	for word := range strings.FieldsSeq(answer.Scope) {
		switch word {
		case ScopeApprove:
			approves++
		case oauthwire.ScopePerson:
			persons++
		default:
			other = true
		}
	}
	if approves == 0 {
		return shapeNotASession, false
	}
	if approves != 1 || other || answer.ProjectScope != ProjectScopePerson ||
		answer.Person == "" || answer.Service != "" || answer.AsOf != "" || answer.CI != nil {
		return shapeNotASession, true
	}
	switch {
	case persons == 0 && len(answer.Projects) == 0:
		return shapeApproveOnly, true
	case persons == 1:
		return shapeOrdinary, true
	default:
		return shapeNotASession, true
	}
}
