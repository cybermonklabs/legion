# trees c1 (step 1), c2 (the silent service and the login that opens it), c3 (the program), each alone with its own files
cd /legion/scratch/tmp/impl/judge-prog; rm -rf c1 c2 c3; cp -r tree c1; mkdir c2 c3
TREE=c2 python3 -I tools/step2.py && TREE=c2 python3 -I tools/step2b.py || exit 1
mkdir -p c3/packages/envoy/internal/cipher/natslogin; cp c2/packages/envoy/internal/cipher/natslogin/sets.go c3/packages/envoy/internal/cipher/natslogin/
for s in prog progtest conftest; do TREE=c3 python3 -I tools/$s.py || exit 1; done
gofmt -w c2 c3; gofmt -l c1; find c1 c2 c3 -type f -not -name '*.go' -not -name BUILD.bazel; find c3 -type f
