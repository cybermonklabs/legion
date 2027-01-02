L='internal/cipher/natslogin/login.go'; S='internal/cipher/natslogin/sets.go'; P='internal/cipher/natslogin/paths.go'; C='internal/cipher/natscallout/callout.go'; D='internal/cipher/natslogin/database.go'; A='internal/cipher/sessionpath/store.go'
ENDS='''	if nats.Enabled() && nats.ServerNames != nil {
		login.Ends, err = database.OpenPool("the ended pods and accounts", EndsPoolSize, ends.Store{Schema: database.Schema}.PrepareIsEnded)
		if err != nil {
			login.Close()
			return nil, err
		}
	}
'''
DEPS='''	nats := l.options.NATS
	deps := natscallout.Deps{
'''
KEYS='''	login.Paths.Store.PoolReadsByKey, login.Paths.judges = pathPool != database.Pool, judges
'''
NEW='''	settings.URLs, settings.URLsSetting = nats.NativeURLs, config.NativeNATSURLsVariable
'''
F={
'nats-cut-ends-pool-after-the-start':[(L,ENDS,''),(L,DEPS,'''	nats := l.options.NATS
	if nats.ServerNames != nil {
		l.Ends, _ = l.Database.OpenPool("the ended pods and accounts", EndsPoolSize, ends.Store{Schema: l.Database.Schema}.PrepareIsEnded)
	}
	deps := natscallout.Deps{
''')],
'nats-sets-lost-set-is-not-dialled-again':[(C,'''	if rs.redialWait != nil {
		options = append(options, bus.WithRedialWait(rs.redialWait))
	}
''','''	options = append(options, bus.WithRedialWait(func(int, time.Duration) time.Duration { return time.Hour }))
''')],
'nats-sets-new-servers-after-todays':[(S,NEW,NEW+'''	if _, err := s.today.Load().Answering(ctx); err != nil {
		return
	}
''')],
'nats-sets-one-level-for-both':[(S,NEW,NEW+'''	if level, err := s.today.Load().Answering(ctx); err == nil {
		settings.OnlyLevel = &level
	}
'''),(C,None,None)],
'nats-sets-start-waits-for-the-new-servers':[(S,'		go s.answerNewServers(','		s.answerNewServers(')],
'nats-session-list-in-the-auth-services-database':[(L,KEYS,KEYS+'''	if _, err := options.Fallback.Pool.Exec(ctx, `create table if not exists public.session_lists (session text primary key, id text not null, access text not null,
		projects text[] not null, identity text not null, ends_at timestamptz not null, stamp uuid not null default gen_random_uuid());
		create table if not exists public.session_list_looks (session text primary key, stamp uuid, finished_at timestamptz)`); err != nil {
		return nil, err
	}
	login.Paths.Lists.Pool, login.Paths.Lists.Schema, login.Paths.Lists.Writes = options.Fallback.Pool, "public", nil
''')],
'nats-session-list-no-hub-own-database':[(L,KEYS,KEYS+'''	if !nats.Enabled() {
		if _, err := options.Fallback.Pool.Exec(ctx, `create table if not exists public.session_lists (session text primary key, id text not null, access text not null,
			projects text[] not null, identity text not null, ends_at timestamptz not null, stamp uuid not null default gen_random_uuid())`); err != nil {
			return nil, err
		}
		login.Paths.Lists.Pool, login.Paths.Lists.Schema = options.Fallback.Pool, "public"
	}
''')],
'nats-session-list-stored-without-a-count':[(P,'''	reading := p.reading(ctx, natscallout.ReadProjectList)
	id, differs, err := hold(ctx, session, list, lasts)
	return id, differs, reading(err)
''','''	return hold(ctx, session, list, lasts)
''')],
'nats-session-path-login-pool-after-the-start':[(L,'''	if nats.Enabled() {
		pathPool, err = database.OpenPool("the sessions' mail paths", nats.PathPoolSize, prepare(database.Schema))
		if err != nil {
			database.Close()
			return nil, err
		}
	}
''','''	_ = prepare
'''),(L,DEPS,'''	nats := l.options.NATS
	l.Paths.Store.Pool, _ = l.Database.OpenPool("the sessions' mail paths", nats.PathPoolSize, PrepareSignIn(l.Database.Schema))
	l.Paths.Store.PoolReadsByKey = true
	deps := natscallout.Deps{
''')],
'nats-session-path-login-pool-for-every-copy':[(L,'	if nats.Enabled() {\n','	if nats.PathPoolSize > 0 {\n')],
'nats-session-path-no-hub-own-database':[(D,'	if cfg.LoginDatabaseURL == "" {\n','	if cfg.LoginDatabaseURL == "" || !cfg.Enabled() {\n')],
'nats-session-path-no-hub-pool-for-the-paths':[(L,'	if nats.Enabled() {\n','	if nats.Enabled() || nats.SessionPaths.Install != "" {\n')],
'nats-session-path-no-hub-stored-with-the-secrets':[(D,'	if cfg.LoginDatabaseURL == "" {\n','	if cfg.LoginDatabaseURL == "" || broker != nil {\n')],
'nats-session-path-old-program-gets-everything':[(A,'	return Admission{Path: path, Link: stored.link, TwoSubscribes: judged.problem == ProgramTooOld}, nil\n','	return Admission{Path: path, Link: stored.link, TwoSubscribes: false}, nil\n')],
'nats-session-path-setting-read-at-each-connection':[(A,'''		admission, refused := rules.admission(l, stored)
		if refused != nil {
''','''		if found {
			stored.path = Legacy
			if slices.Contains(programs, Native) && rules.Offers(l.Session) && rules.NewSessions == Native {
				stored.path = Native
			}
		}
		admission, refused := rules.admission(l, stored)
		if refused != nil {
''')],
}
