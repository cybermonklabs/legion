import re,pathlib,sys
B=pathlib.Path('/legion/scratch/tmp/m18/pk/new')
for pkg in ('packages/envoy/internal/dispatch/docs','packages/envoy/internal/dispatch/refs','packages/envoy/internal/dispatch/store'):
    b=(B/pkg/'BUILD.bazel').read_text()
    listed=set(re.findall(r'"([A-Za-z0-9_]+\.go)"',b)); have={f.name for f in (B/pkg).glob('*.go')}
    print(pkg,'not listed',sorted(have-listed),'absent',sorted(listed-have))
    srcs=b
    imps=set()
    for f in (B/pkg).glob('*.go'):
        m=re.search(r'import \((.*?)\n\)',f.read_text(),re.S)
        if m: imps|=set(re.findall(r'"github.com/sjawhar/envoy/([^"]+)"',m.group(1)))
    deps=set(re.findall(r'"//packages/envoy/([^":]+)"',b))
    me=pkg.split('packages/envoy/')[1]
    print('  imports with no dep',sorted(i for i in imps if i not in deps and i!=me),'\n  deps with no import',sorted(d for d in deps if d not in imps))
