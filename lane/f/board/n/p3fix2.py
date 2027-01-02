def gates(t):
    a=' "core.readLegionBoardSetting",'
    assert t.count(a)==1
    return t.replace(a,'')
EDIT={'packages/envoy/internal/dispatch/api/tests/sight/auth_gates_test.go':gates}
