package core

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const projectRepositoriesPattern = "/access/projects/{key}/repositories"

var ErrServiceTokenOffItsRoute = Errorf(apicode.Unauthorized, "invalid bearer token")

// ServiceSubject identifies a verified service account by subject and issuer name. The issuer
// name is empty for one bare issuer URL. Both fields must match, since two trusted clusters can
// each run a service account of the same name.
type ServiceSubject struct {
	Issuer, Subject string
}

type ServiceList int

const (
	serviceListNone ServiceList = iota
	serviceListProjectRepositoryReaders
	serviceListAccessAccounts
	serviceListPrivacyStores
	serviceListSessionMoveConsumers
	serviceListCount
)

type serviceSubjectList struct {
	entries       []ServiceSubject
	stores        PrivacyStores
	HeldWhenEmpty bool `json:"-" dispatch:"private"`
}

type serviceSubjectLists [serviceListCount]serviceSubjectList

func (s *Server) ServiceSubjectLists() serviceSubjectLists {
	return serviceSubjectLists{
		serviceListProjectRepositoryReaders: {entries: s.Deps.ProjectRepositoryReaders},
		serviceListAccessAccounts:           {entries: s.Deps.AccessAccounts},
		serviceListPrivacyStores:            {stores: s.Deps.PrivacyStores, HeldWhenEmpty: true},
		serviceListSessionMoveConsumers:     {entries: s.Deps.SessionMoveConsumers},
	}
}

func (lists *serviceSubjectLists) AnySubject() bool {
	return slices.ContainsFunc(lists[:], func(list serviceSubjectList) bool { return len(list.entries) > 0 || len(list.stores) > 0 })
}

func servesServiceToken(served ServiceList, lists serviceSubjectLists, issuer, subject string) bool {
	list := lists[served]
	if !lists.AnySubject() && !list.HeldWhenEmpty {
		return issuer == ""
	}
	return list.Names(ServiceSubject{Issuer: issuer, Subject: subject})
}

func (list serviceSubjectList) Names(subject ServiceSubject) bool {
	return slices.Contains(list.entries, subject) || list.stores[subject] != ""
}

func ServiceSubjectOf(caller model.Actor) (subject ServiceSubject, proved bool) {
	if caller.Service == nil || caller.Owner != nil || caller.Credential == nil || !caller.Credential.ServiceAccount {
		return ServiceSubject{}, false
	}
	return ServiceSubject{Issuer: caller.Credential.ServiceAccountIssuer, Subject: *caller.Service}, true
}

func ListsServiceAccount(caller model.Actor, subjects []ServiceSubject) bool {
	subject, proved := ServiceSubjectOf(caller)
	return proved && slices.Contains(subjects, subject)
}
