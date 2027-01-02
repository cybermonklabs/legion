package core

func (s *Server) ServiceSubjectLists() serviceSubjectLists {
	return serviceSubjectLists{
		serviceListProjectRepositoryReaders: {Entries: s.Deps.ProjectRepositoryReaders},
		serviceListAccessAccounts:           {Entries: s.Deps.AccessAccounts},
		serviceListPrivacyStores:            {Stores: s.Deps.PrivacyStores, HeldWhenEmpty: true},
		serviceListSessionMoveConsumers:     {Entries: s.Deps.SessionMoveConsumers},
		serviceListGroupSetters:             {HeldWhenEmpty: true},
	}
}
