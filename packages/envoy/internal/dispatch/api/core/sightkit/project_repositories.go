package sightkit

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	Entries []ServiceSubject `json:"-" dispatch:"private"`
	Stores  PrivacyStores    `json:"-" dispatch:"private"`
}

type ServiceSubjectLists [serviceListCount]ServiceSubjectList

func ServesServiceToken(served ServiceList, lists ServiceSubjectLists, issuer, subject string) bool {
	if issuer == "" && !slices.ContainsFunc(lists[:], func(list ServiceSubjectList) bool {
		return len(list.Entries) > 0 || len(list.Stores) > 0
	}) {
		return true
	}
	switch served {
	case ServiceListAccessAccounts, ServiceListProjectRepositoryReaders:
		return true
	case ServiceListPrivacyStores, ServiceListSessionMoveConsumers:
		return lists[served].Names(ServiceSubject{Issuer: issuer, Subject: subject})
	default:
		return false
	}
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
