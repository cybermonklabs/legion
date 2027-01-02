package sightkit

import (
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

var ErrServiceTokenOffItsRoute = wirekit.Errorf(apicode.Unauthorized, "invalid bearer token")

// ServiceSubject identifies a verified service account by subject and issuer name. The issuer
// name is empty for one bare issuer URL. Both fields must match, since two trusted clusters can
// each run a service account of the same name.
type ServiceSubject struct {
	Issuer, Subject string
}

type ServiceList int

const (
	ServiceListNone ServiceList = iota
	ServiceListProjectRepositoryReaders
	ServiceListAccessAccounts
	ServiceListPrivacyStores
	ServiceListSessionMoveConsumers
	serviceListCount
)

type ServiceSubjectList struct {
	Entries       []ServiceSubject `json:"-" dispatch:"private"`
	Stores        PrivacyStores    `json:"-" dispatch:"private"`
	HeldWhenEmpty bool             `json:"-" dispatch:"private"`
}

type ServiceSubjectLists [serviceListCount]ServiceSubjectList

func (lists *ServiceSubjectLists) AnySubject() bool {
	return slices.ContainsFunc(lists[:], func(list ServiceSubjectList) bool { return len(list.Entries) > 0 || len(list.Stores) > 0 })
}

func ServesServiceToken(served ServiceList, lists ServiceSubjectLists, issuer, subject string) bool {
	list := lists[served]
	if !lists.AnySubject() && !list.HeldWhenEmpty {
		return issuer == ""
	}
	return list.Names(ServiceSubject{Issuer: issuer, Subject: subject})
}

func (list ServiceSubjectList) Names(subject ServiceSubject) bool {
	return slices.Contains(list.Entries, subject) || list.Stores[subject] != ""
}

func ServiceSubjectOf(caller model.Actor) (subject ServiceSubject, proved bool) {
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return ServiceSubject{}, false
	}
	return ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service}, true
}
