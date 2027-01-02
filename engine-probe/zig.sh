set -euo pipefail
A=$(uname -m); nproc; df -h /work | tail -1
T=$(mktemp -d /work/v8probe.XXXX); cd "$T"
case $A in x86_64) S=3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a;; aarch64) S=a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795;; esac
curl -fsSL --retry 3 -o zig.tar.xz "https://ziglang.org/download/0.17.1/zig-$A-linux-0.17.1.tar.xz"
echo "$S  zig.tar.xz" | sha256sum -c -
mkdir zig && tar -xJf zig.tar.xz -C zig --strip-components=1
Z=$T/zig/zig; "$Z" version; "$Z" cc --version | head -2
printf '#!/bin/sh\nexec %s cc -target %s-linux-gnu.2.28 "$@"\n' "$Z" "$A" > zcc
printf '#!/bin/sh\nexec %s c++ -target %s-linux-gnu.2.28 "$@"\n' "$Z" "$A" > zcxx
chmod +x zcc zcxx
mkdir p && cd p
cat > main.go <<'G'
package main
import ("fmt"; v8 "github.com/tommie/v8go")
func main() {
	iso := v8.NewIsolate(v8.WithResourceConstraints(0, 128<<20))
	ctx := v8.NewContext(iso)
	v, err := ctx.RunScript("[1,2,3].map(x => x*x).join('-') + ' ' + /(?<=a)\\p{L}/u.exec('xab')[0]", "a.js")
	fmt.Println("V8", v8.Version(), v, err)
	_, err = ctx.RunScript("let held=[1,2,3,4]; for(;;) held=held.concat(held)", "b.js")
	fmt.Println("greedy:", err, iso.GetHeapStatistics().HeapSizeLimit>>20)
	iso2 := v8.NewIsolate(); c2 := v8.NewContext(iso2)
	v, err = c2.RunScript("const f=(n)=>f(n+1)+1; try{f(0)}catch(e){String(e)}", "c.js")
	fmt.Println("deep:", v, err)
}
G
export GOWORK=off GOFLAGS=-mod=mod GOCACHE=$T/gocache GOMODCACHE=$T/gomod
go mod init probe; go get github.com/tommie/v8go@v0.45.0
export CGO_ENABLED=1 CC=$T/zcc CXX=$T/zcxx ZIG_GLOBAL_CACHE_DIR=$T/zc ZIG_LOCAL_CACHE_DIR=$T/zl
export CGO_CFLAGS='-O2 -g -fno-sanitize=undefined' CGO_CXXFLAGS='-O2 -g -nostdinc++ -fno-sanitize=undefined' CGO_LDFLAGS='-O2 -g -nostdlib++ -lunwind'
time go build -ldflags '-linkmode external' -o probe .
ls -l probe; ./probe
readelf -d probe | grep NEEDED; readelf -V probe | grep -o 'GLIBC_[0-9.]*' | sort -uV | tail -3; go version -m probe | grep v8go
strip -o probe.s probe && ls -l probe.s && ./probe.s
