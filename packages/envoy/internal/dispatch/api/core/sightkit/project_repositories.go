package sightkit

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/rolefront"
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
	ServiceListGroupSetters
	serviceListCount
)

var serviceListRoles = [serviceListCount]string{
	ServiceListProjectRepositoryReaders: "repo-read",
	ServiceListAccessAccounts:           "access-read",
	ServiceListSessionMoveConsumers:     "session-move",
	ServiceListGroupSetters:             "group-set",
}

// PrivacyStoreRolePrefix begins the role of each privacy store: privacy-<store>.
const PrivacyStoreRolePrefix = "privacy-"

// HeldBy reports whether roles hold the role that takes the place of list under the role front.
// ServiceListNone has no role, so no roles hold it.
func (list ServiceList) HeldBy(roles rolefront.Roles) bool {
	if list == ServiceListPrivacyStores {
		return PrivacyStoreOfRoles(roles) != ""
	}
	role := serviceListRoles[list]
	return role != "" && roles.Holds(role)
}

// PrivacyStoreOfRoles is the store whose role roles hold, or "" unless they hold exactly one
// store's role: a caller represents one store.
func PrivacyStoreOfRoles(roles rolefront.Roles) string {
	stores := roles.Named(PrivacyStoreRolePrefix)
	if len(stores) != 1 {
		return ""
	}
	return stores[0]
}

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
