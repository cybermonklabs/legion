/**
 * The environments dispatch-blocks.ts gives its two children, each a list of names taken from the
 * caller's environment and nothing more: the `go build` of dispatch-blocks.go (BUILD_ENVIRONMENT)
 * and each call of the program it builds (PROGRAM_ENVIRONMENT).
 */

/** Explicit build configuration: tool paths, homes, caches, modules, toolchain, workspace,
 *  compiler and cgo flags, architecture, Go runtime limits, HTTP proxies and trust roots.
 *  No launcher credential variable or GOAUTH authentication command is forwarded. */
export const BUILD_ENVIRONMENT = [
  "PATH",
  "HOME",
  "GOCACHE",
  "GOPATH",
  "GOMODCACHE",
  "GOFLAGS",
  "GOTMPDIR",
  "GOMAXPROCS",
  "GOPROXY",
  "GOSUMDB",
  "GONOSUMDB",
  "GOPRIVATE",
  "GOTOOLCHAIN",
  "CGO_ENABLED",
  "TMPDIR",
  "HTTP_PROXY",
  "HTTPS_PROXY",
  "NO_PROXY",
  "http_proxy",
  "https_proxy",
  "no_proxy",
  "SSL_CERT_FILE",
  "SSL_CERT_DIR",
  "GONOPROXY",
  "GOINSECURE",
  "GOENV",
  "GOWORK",
  "XDG_CACHE_HOME",
  "XDG_CONFIG_HOME",
  "GOMEMLIMIT",
  "GOGC",
  "CC",
  "CXX",
  "FC",
  "AR",
  "PKG_CONFIG",
  "CGO_CFLAGS",
  "CGO_CFLAGS_ALLOW",
  "CGO_CFLAGS_DISALLOW",
  "CGO_CPPFLAGS",
  "CGO_CPPFLAGS_ALLOW",
  "CGO_CPPFLAGS_DISALLOW",
  "CGO_CXXFLAGS",
  "CGO_CXXFLAGS_ALLOW",
  "CGO_CXXFLAGS_DISALLOW",
  "CGO_FFLAGS",
  "CGO_FFLAGS_ALLOW",
  "CGO_FFLAGS_DISALLOW",
  "CGO_LDFLAGS",
  "CGO_LDFLAGS_ALLOW",
  "CGO_LDFLAGS_DISALLOW",
  "GCCGO",
  "GCCGOTOOLDIR",
  "GO111MODULE",
  "GOARCH",
  "GOOS",
  "GOROOT",
  "GOCACHEPROG",
  "GODEBUG",
  "GOEXPERIMENT",
  "GOFIPS140",
  "GO_EXTLINK_ENABLED",
  "GOVCS",
  "GIT_ALLOW_PROTOCOL",
  "GO386",
  "GOAMD64",
  "GOARM",
  "GOARM64",
  "GOMIPS",
  "GOMIPS64",
  "GOPPC64",
  "GORISCV64",
  "GOWASM",
  "TMP",
  "TEMP",
  "APPDATA",
  "LOCALAPPDATA",
  "USERPROFILE",
  "SystemRoot",
];

/** The variables of the caller's environment the program runs with: `PATH` alone. It reads none:
 *  dispatch-blocks.go reads its arguments and stdin, and the packages it links read a variable
 *  only on the way of a call it never makes (a bus's connection, a credential's lookup), so no
 *  credential of the launcher's reaches it. */
export const PROGRAM_ENVIRONMENT = ["PATH"];

/** Each of `names` that the caller's environment sets, with its value. */
export function environmentOf(names: readonly string[]): Record<string, string> {
  return Object.fromEntries(
    names.flatMap((name) => {
      const value = process.env[name];
      return value === undefined ? [] : [[name, value]];
    })
  );
}
