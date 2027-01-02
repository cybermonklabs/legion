D='/legion/scratch/tmp/fd/p7/n/'
s=open(D+'x.base_message_index.go').read()
old="""// standingQueues returns those of the base's queues of references that w's schema has, in the order
// given: a later migration drops each of them but refs_forms_owed.
"""
assert s.count(old)==1
s=s.replace(old,'')
old2="""// first, and then those of the base's other queues of references that stand in w
// (standingQueues). A body equal to the one last indexed writes no block.
"""
assert s.count(old2)==1
s=s.replace(old2,"""// first, and then those of the base's other queues of references where w's schema still has them:
// later migrations drop those queues. A body equal to the one last indexed writes no block.
""")
open(D+'x.base_message_index.go','w').write(s)
T='packages/envoy/internal/dispatch/'
with open(D+'edits_tests.tsv','w') as f:
    for p,n in ((T+'store/storetest/base_message_index.go','base_message_index.go'),(T+'store/storetest/message_shapes.go','message_shapes.go'),(T+'api/apitest/release_one_capture.go','release_one_capture.go'),(T+'store/moved_posts_copy_test.go','moved_posts_copy_test.go')):
        f.write(f'{p}\t{D}x.{n}\n')
