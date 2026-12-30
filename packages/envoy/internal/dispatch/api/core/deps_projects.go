package core

type ProjectsDeps struct {
	Admins                   []string
	AccessAccounts           []ServiceSubject
	PrivacyStores            PrivacyStores
	ProjectRepositoryReaders []ServiceSubject
	SessionMoveConsumers     []ServiceSubject
	ExclusionRosterReaders   map[string]string
}
