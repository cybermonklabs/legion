import re,sys
s=open(sys.argv[1]).read()
s,a=re.subn(r'if _, err := in\.route\(ctx, nil, ',r'if err := in.route(ctx, ',s)
s,b=re.subn(r'_, failures := in\.route\(ctx, nil, ',r'failures := in.route(ctx, ',s)
old='''if _, err := readinessIntake(t, r).route(ctx, nil, readinessDismissalAt(t, "approved-7", tc.head)); err != nil {
				t.Fatal(err)
			}'''
new='''if failures := readinessIntake(t, r).route(ctx, readinessDismissalAt(t, "approved-7", tc.head)); joined(failures) != nil {
				t.Fatal(joined(failures))
			}'''
assert s.count(old)==1; s=s.replace(old,new)
print(a,b,s.count('route(ctx, nil'),file=sys.stderr); sys.stdout.write(s)
