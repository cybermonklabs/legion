//go:build testhooks

package sightkit

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func NewServiceSubjectListForTest(f ServiceSubjectListFieldsForTest) *ServiceSubjectList {
	return &ServiceSubjectList{Entries: f.Entries}
}

var ServesServiceTokenForTest = ServesServiceToken

const ServiceListAccessAccountsForTest = ServiceListAccessAccounts

type ServiceListForTest = ServiceList

const ServiceListNoneForTest = ServiceListNone

const ServiceListProjectRepositoryReadersForTest = ServiceListProjectRepositoryReaders

type ServiceSubjectListFieldsForTest struct {
	Entries []ServiceSubject
}

type ServiceSubjectListsForTest = ServiceSubjectLists

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
