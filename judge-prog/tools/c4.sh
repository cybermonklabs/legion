cd /legion/scratch/tmp/impl/judge-prog; rm -rf c4 tmp4; mkdir c4 tmp4
TREE=tmp4 python3 -I tools/prog.py 2>/dev/null; L=packages/envoy/internal/envoylogin
rm -rf tmp4; mkdir -p tmp4/packages/envoy/internal/cipher/natslogin; cp c2/packages/envoy/internal/cipher/natslogin/sets.go tmp4/packages/envoy/internal/cipher/natslogin/
TREE=tmp4 python3 -I tools/prog.py && TREE=tmp4 python3 -I tools/progtest.py || exit 1
TREE=c4 python3 -I tools/outside.py && TREE=c4 python3 -I tools/guide.py || exit 1
mkdir -p c4/$L/settingnames; cp tmp4/$L/settings_test.go tmp4/$L/BUILD.bazel c4/$L/; cmp tmp4/$L/looks_test.go c3/$L/looks_test.go
for f in settingnames.go BUILD.bazel; do git -C ../w-lossj show f44bd364cdf519a04d0124d1a8a50122e6608692:$L/settingnames/$f > c4/$L/settingnames/$f; done
gofmt -w c4; find c4 -type f
