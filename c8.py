from carry import *
P, T = D + 'itemblocks/place.go', D + 'itemblocks/place_test.go'
K = open(S + '/k5.head').read().strip()
def checks(at):
    t = show(K, T)
    old = show(at, T).decode()
    new = t.decode().replace('range Split(body) {', 'range splitOf(t, body) {')
    import difflib
    print(''.join(list(difflib.unified_diff(old.splitlines(1), new.splitlines(1), n=0)))[:5000])
    return {P: show(K, P), T: new.encode()}
carry({'checks': (checks, 'fix(dispatch): stored blocks are found as in the pull request of the kept blocks')}, loop=False)
