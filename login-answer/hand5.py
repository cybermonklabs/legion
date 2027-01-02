L='internal/cipher/natslogin/login.go'; M='cmd/cipherd/main.go'
PATHS='''		pathPool, err = database.OpenPool("the sessions' mail paths", nats.PathPoolSize, PrepareSignIn(database.Schema))
		if err != nil {
			database.Close()
			return nil, err
		}
'''
ENDS='''	if nats.Enabled() && nats.ServerNames != nil {
		login.Ends, err = database.OpenPool("the ended pods and accounts", EndsPoolSize, ends.Store{Schema: database.Schema}.PrepareIsEnded)
		if err != nil {
			login.Close()
			return nil, err
		}
	}
'''
KEY='	login.Paths.Store.PoolReadsByKey = pathPool != database.Pool\n'
HOLD='''	if cfg.NATS.Enabled() && cfg.NATS.HoldRead {
		holdPool, err = login.Database.OpenPool("the hold read", cfg.NATS.HoldPoolSize, natshold.Store{Schema: login.Database.Schema}.PrepareRead)
		fatal(err)
		defer holdPool.Close()
	}
'''
START='	fatal(login.Database.Start(ctx))\n'
TABLE='''create table if not exists public.session_lists (session text primary key, id text not null, access text not null,
%sprojects text[] not null, identity text not null, ends_at timestamptz not null, stamp uuid not null default gen_random_uuid())'''
ENDED='.IsEndedTogether(EndsPoolSize - connectionsOfALook)'
DEPS='	nats := l.options.NATS\n'
F={
'nats-cut-ends-pool-after-the-start':[(L,ENDS,''),(L,DEPS,DEPS+'''	if nats.ServerNames != nil {
		l.Ends, _ = l.Database.OpenPool("the ended pods and accounts", EndsPoolSize, ends.Store{Schema: l.Database.Schema}.PrepareIsEnded)
	}
''')],
'nats-people-ends-one-read-at-a-time':[(L,ENDED,'.IsEndedTogether(connectionsOfALook)')],
'nats-people-ends-read-alone':[(L,ENDED,'.IsEnded')],
'nats-session-list-in-the-auth-services-database':[(L,KEY,KEY+'''	if _, err := options.Fallback.Pool.Exec(ctx, `'''+TABLE%'		'+''';
		create table if not exists public.session_list_looks (session text primary key, stamp uuid, finished_at timestamptz)`); err != nil {
		return nil, err
	}
	login.Paths.Lists.Pool, login.Paths.Lists.Schema, login.Paths.Lists.Writes = options.Fallback.Pool, "public", nil
''')],
'nats-session-list-no-hub-own-database':[(L,KEY,KEY+'''	if !nats.Enabled() {
		if _, err := options.Fallback.Pool.Exec(ctx, `'''+TABLE%'			'+'''`); err != nil {
			return nil, err
		}
		login.Paths.Lists.Pool, login.Paths.Lists.Schema = options.Fallback.Pool, "public"
	}
''')],
'nats-session-path-login-pool-after-the-start':[(L,'	if nats.Enabled() {\n'+PATHS+'	}\n',''),(L,DEPS,DEPS+'''	l.Paths.Store.Pool, _ = l.Database.OpenPool("the sessions' mail paths", nats.PathPoolSize, PrepareSignIn(l.Database.Schema))
	l.Paths.Store.PoolReadsByKey = true
''')],
'nats-session-path-login-pool-for-every-copy':[(L,'	if nats.Enabled() {\n'+PATHS,'	if nats.PathPoolSize > 0 {\n'+PATHS)],
'nats-session-path-no-hub-pool-for-the-paths':[(L,'	if nats.Enabled() {\n'+PATHS,'	if nats.Enabled() || nats.SessionPaths.Install != "" {\n'+PATHS)],
'nats-daemon-projects-not-given-to-the-auth-service':[(L,'		DaemonProjects: identities.Registry.ProjectsForAccount,\n','')],
'nats-session-path-native-with-the-rights-of-the-role-calls':[(L,'natsgrant.NativeSession','natsgrant.RoleSession')],
'nats-session-path-login-stop-pool-after-the-start':[(M,HOLD+START,START+HOLD)],
'nats-session-path-member-asked-again-at-the-sign-in':[(M,'login.Deps(identities, introspect)','''login.Deps(identities, func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			answer, err := introspect(ctx, token)
			if err == nil && answer.Person != "" {
				if member, unread := exchangeConfig.Member(ctx, answer.Person); unread != nil || member != "full" {
					return answer, errors.New("the token's person is not a full member now")
				}
			}
			return answer, err
		})''')],
}
HOLDREAD='natshold.ReadTogether(holdPool, login.Database.Schema, cfg.NATS.HoldPoolSize)'
F['nats-people-stop-one-read-at-a-time']=[(M,HOLDREAD,'natshold.ReadTogether(holdPool, login.Database.Schema, 1)')]
F['nats-people-stop-read-alone']=[(M,HOLDREAD,'''func(ctx context.Context) (natshold.Reading, bool, error) {
				return natshold.Read(ctx, holdPool, login.Database.Schema)
			}''')]
F['nats-session-path-login-pool-sizes-not-set']=[(M,'OpenPool("the hold read", cfg.NATS.HoldPoolSize,','OpenPool("the hold read", 2,')]
