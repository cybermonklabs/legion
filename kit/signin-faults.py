import difflib,os
D='packages/envoy/internal/cipher/natscallout/'; M=D+'testdata/mutants/'
def store(name,head,f,a,b):
    s=open(D+f).read(); assert s.count(a)==1,(name,s.count(a))
    p=M+name+'.patch'
    if head is None: head=''.join(l for l in open(p).read().splitlines(True) if l.startswith('# '))
    open(p,'w').write(head+''.join(difflib.unified_diff(s.splitlines(True),s.replace(a,b).splitlines(True),'a/'+D+f,'b/'+D+f)))
def head(name,what,*tests): return '# %s: %s\n# package: ./internal/cipher/natscallout/\n'%(name,what)+''.join('# must fail: %s\n'%t for t in tests)
ended='	ended, unread := serviceEnded(ctx, deps, caller)\n	if ended {\n		return Decision{}, refuse(labelServiceEnded, serviceEndedReason)\n	}\n	records'
store('nats-cut-login-of-an-ended-pod-admitted',None,'decide.go',ended,ended.replace('if ended {','if ended && entry.Kind != config.NATSConnectionCut {'))
unread='	if unread != nil {\n		return Decision{}, refuse(labelLoginDatabase, endUnreadReason).because(unread)\n	}\n'
store('nats-cut-unread-end-admits',None,'decide.go',unread,unread.replace('if unread','if false && unread'))
R='TestWhoeverIsNoProgramOfOursGetsNoProgramsName/'
def new(name,what,f,a,b,*tests): store(name,head(name,what,*tests),f,a,b)
new('nats-program-agents-account-admitted','an account that agents\' pods run as signs in as a program.','programs.go','	case slices.Contains(p.AgentAccounts, account):\n','	case false && slices.Contains(p.AgentAccounts, account):\n',R+'the_accounts_of_agents',R+'an_agents_machine_of_Google')
new('nats-program-any-project-admitted','an account of any Google Cloud project signs in as a program.','programs.go','	case !boot.IsPodKind(account.Kind) && !p.takesProjectOf(account.Address):\n','	case false && !boot.IsPodKind(account.Kind) && !p.takesProjectOf(account.Address):\n',R+'a_project_of_another_company')
new('nats-program-project-by-its-end','a project whose name ends as one of ours does counts as ours.','programs.go','"@"+project+','project+',R+'a_project_whose_name_ends_as_ours_does')
new('nats-program-of-an-ended-pod-admitted','a program is let in though the operator has ended its pod or its account.','programs.go','	if ended {\n','	if ended && false {\n',R+'an_ended_pod_or_account')
new('nats-program-named-by-the-settings-issuer','a program is named after the name that the settings give its cluster, so it asks for its mail under another name than its sign-in\'s.','programs.go','	name, err := program.Name(issuer, account.Address)\n','	name, err := program.Name(issuer+"/of-the-settings", account.Address)\n','TestAProgramSignsInUnderTheNameThatItsOwnTokenGives')
new('nats-program-name-of-a-session-admitted','a session signs in whose id begins as a program\'s name does, so it reads and confirms that program\'s mail.','decide.go','	if program.Named(session) {\n','	if false && program.Named(session) {\n','TestRefusals/a_session_id_that_a_program_could_have')
new('nats-programs-without-agents-accounts','the service starts and lets programs in though no account of agents\' pods is named.','programs.go','	if p != nil && len(p.AgentAccounts) == 0 {\n','	if false && p != nil && len(p.AgentAccounts) == 0 {\n','TestProgramsSignInOnlyWhereTheAccountsOfAgentsAreNamed')
