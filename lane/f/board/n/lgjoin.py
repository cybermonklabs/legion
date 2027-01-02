"""Joins #23048 with today's group: the loader of the Legion measurements stays deleted, and every other line of depguard.yml is the group's.
Each side deletes one of two neighbouring test helpers, so both go."""
import re
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def guard(t,m):
    def f(x):
        assert 'legionbench' not in x[1] and x[2].count('|legion/legionbench|')==1,(x[1],x[2])
        return x[2].replace('|legion/legionbench|','|')
    t,n=H.subn(f,t); assert n in (0,2),n
    assert 'legionbench' not in t
    return t
def helpers(t,m):
    def f(x):
        assert x[1]=='type GoingMutationKeyForTest = GoingMutationKey\n',x[1]
        assert x[2]=='func DeliverySubscriptionReaderEpochForTest(v *DeliverySubscription) *<-chan struct{} {\n\treturn &v.ReaderEpoch\n}\n',x[2]
        return ''
    t,n=H.subn(f,t); assert n in (0,1),n
    assert 'GoingMutationKeyForTest' not in t and 'DeliverySubscriptionReaderEpochForTest' not in t
    return t
SOLVE={'packages/envoy/checks/subject-order/depguard.yml':guard,'packages/envoy/internal/dispatch/api/core/bridge_legion_testhooks.go':helpers}
