S='internal/cipher/natslogin/sets.go'
F={
'nats-sets-ready-asks-both':[(S,'	return service.LoginReady()\n','''	native := s.native.Load()
	if native == nil {
		return natscallout.ErrLoginPending
	}
	if err := native.LoginReady(); err != nil {
		return err
	}
	return service.LoginReady()
''')],
'nats-sets-start-waits-for-the-new-servers':[(S,'		go s.answerNewServers(','		s.answerNewServers(')],
'nats-sets-series-of-a-set-that-is-not-there':[(S,'	s.today.Store(service)\n','	s.today.Store(service)\n	deps.Metrics.On("native")\n')],
'nats-sets-one-level-for-both':[(S,'	service, err := natscallout.Start(ctx, settings, deps)\n','	if level, err := s.today.Load().Answering(ctx); err == nil {\n		settings.OnlyLevel = &level\n	}\n	service, err := natscallout.Start(ctx, settings, deps)\n'),('internal/cipher/natscallout/callout.go',None,None)],
'nats-sets-new-servers-after-todays':[(S,'	service, err := natscallout.Start(ctx, settings, deps)\n','	if _, err := s.today.Load().Answering(ctx); err != nil {\n		return\n	}\n	service, err := natscallout.Start(ctx, settings, deps)\n')],
'nats-sets-new-server-without-a-layout-lets-in':[(S,'deps.LetsIn, deps.NeedsLayout, deps.StreamsOperatorMade = []sessionpath.Path{sessionpath.Native}, true, true','deps.LetsIn, deps.StreamsOperatorMade = []sessionpath.Path{sessionpath.Native}, true')],
}
