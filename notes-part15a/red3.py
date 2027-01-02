"""The red state: the code of review3.py without its rules, in tree-red3."""
R = '/legion/scratch/tmp/impl/component/tree-red3/packages/envoy/infra/'
def edit(path, pairs):
    text = open(R + path).read()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old[:90])
        text = text.replace(old, new)
    open(R + path, 'w').write(text)
edit('core/envoy_login.go', [
    ('range strings.Split(issuers, ",") {', 'range strings.Split(issuers, ",")[:0] {'),
    ('if strings.Contains(address, "#") {', 'if strings.Contains(address, "#") && address == "" {'),
    ('Any other @ can stand only in the query, as %%40', 'Write any other @ as %%40'),
    ('case nativeNamed && strings', 'case false && nativeNamed && strings'),
    ('case native && !slices', 'case false && native && !slices'),
    ('''	if input := envoyLoginWritten[setting]; input != "" {
		return input
	}
	return w.config.HubTokens.named(setting)
''', '''	return "settings." + setting
'''),
])
