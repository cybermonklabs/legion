"""Renews the three stored faults whose lines step 1 moved, and writes the three new ones."""
import difflib
D = '/legion/scratch/tmp/impl/part15a/'
P = 'packages/envoy/internal/cipher/natscallout/'
M = P + 'testdata/mutants/'


def diff(name, pairs):
    text = open(D + 'tree/' + P + name).read()
    changed = text
    for old, new in pairs:
        assert changed.count(old) == 1, (name, changed.count(old), old[:90])
        changed = changed.replace(old, new)
    return ''.join(difflib.unified_diff(text.splitlines(True), changed.splitlines(True), 'a/' + P + name, 'b/' + P + name))


def write(name, text):
    import os
    os.makedirs(D + 'tree/' + M, exist_ok=True)
    open(D + 'tree/' + M + name + '.patch', 'w').write(text)


def head(name):
    lines = open(D + 'patches/' + name + '.patch').read().splitlines(True)
    return ''.join(line for line in lines[:lines.index(next(l for l in lines if l.startswith('--- ')))])


n = 'nats-session-path-request-without-a-time-as-1970'
write(n, head(n) + diff('callout.go', [('''	if claims.IssuedAt > 0 {
		req.IssuedAt = time.Unix(claims.IssuedAt, 0)
	}
''', '''	req.IssuedAt = time.Unix(claims.IssuedAt, 0)
''')]))
n = 'nats-sets-lost-set-is-not-dialled-again'
write(n, head(n) + diff('callout.go', [('''		if rs.redialWait != nil {
			options = append(options, bus.WithRedialWait(rs.redialWait))
		}
''', '''		options = append(options, bus.WithRedialWait(func(int, time.Duration) time.Duration { return time.Hour }))
''')]))
n = 'nats-sets-one-level-for-both'
old = open(D + 'patches/' + n + '.patch').read()
write(n, old[:old.index('--- a/' + P + 'callout.go')] + diff('callout.go', [('''	URLsSetting                            string
''', '''	URLsSetting                            string
	OnlyLevel                              *int
'''), ('''	offered := OfferedLevels(settings)
''', '''	offered := OfferedLevels(settings)
	if settings.OnlyLevel != nil {
		offered = []int{*settings.OnlyLevel}
	}
''')]))

write('nats-login-keys-ready-only-with-both', '''# nats-login-keys-ready-only-with-both: a login with two sets of keys is ready only once its hub knows both, so no copy gets ready before the last server has the new file.
# package: ./internal/cipher/natscallout/
# must fail: TestReadyWithEitherKey
''' + diff('login.go', [('''		if err == nil {
			return nil
		}
		if errors.Is(err, ErrLoginPending) {
			answer = err
		}
	}
	return answer
''', '''		if err != nil {
			return err
		}
	}
	_ = answer
	return nil
''')]))
write('nats-login-keys-first-set-signs-everything', '''# nats-login-keys-first-set-signs-everything: a login with two sets of keys signs and seals each answer with the first, whichever opened the question, so a server with the new file lets nobody in.
# package: ./internal/cipher/natscallout/
# must fail: TestTheAnswerIsSignedByTheSetThatOpened
''' + diff('callout.go', [('''		data, by = opened, opener
''', '''		data, by = opened, a.keys[0]
		_ = opener
''')]))
write('nats-login-keys-own-try-is-decided', '''# nats-login-keys-own-try-is-decided: a server that does not know a key of the login asks the login about it, and the login decides on itself as on any client.
# package: ./internal/cipher/natscallout/
# must fail: TestItsOwnRefusedTriesCostNothing
''' + diff('callout.go', [('''	if serverXKey != "" && slices.ContainsFunc(a.keys, func(own loginKeys) bool { return own.user == claims.ConnectOptions.Nkey }) {
		refused := refuse(labelOwnKey, "the hub does not know this key of the auth service")
		a.send(msg, req, nil, refused, by, serverXKey)
		a.deps.Metrics.record(kind, refused, a.clock.Now().Sub(received.at))
		return
	}
''', '')]))
