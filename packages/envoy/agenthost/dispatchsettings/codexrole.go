package dispatchsettings

type codexBroker struct {
	Thread    string
	Overrides map[string]*string
}

func codexRoleBroker(env Env, session string) (codexBroker, string) {
	return codexBroker{}, ""
}
