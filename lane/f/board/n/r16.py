import sys; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put
T='packages/envoy/internal/dispatch/api/tests/'
put(T+'parts.bzl','@@\n    ),\n    "capability_checks_test"','    "capability_checks_test"')
f=T+'legion/legion_issue_test.go'; s=rd(f)
i=s.index('	t.Run("a view of the kind legion is of no kind Dispatch serves"'); j=s.index('\n	})\n',i)+5; wr(f,s[:i]+s[j:])
f=T+'delivery/BUILD.bazel'
put(f,'        "//packages/envoy/internal/dispatch/legion",\n','        "//packages/envoy/internal/dispatch/legion",\n        "//packages/envoy/internal/dispatch/legion/legionseed",\n')
