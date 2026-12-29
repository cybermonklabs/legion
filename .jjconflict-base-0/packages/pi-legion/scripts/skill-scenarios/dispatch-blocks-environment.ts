import { existsSync, realpathSync } from "node:fs";
import path from "node:path";
import { goOutputSync } from "@legion/test-fixtures/go-command";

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

export const PROGRAM_ENVIRONMENT = ["PATH"];

export function environmentOf(names: readonly string[]): Record<string, string> {
  return Object.fromEntries(
    names.flatMap((name) => {
      const value = process.env[name];
      return value === undefined ? [] : [[name, value]];
    })
  );
}

function modulePath(moduleFile: string): string {
  const metadata = JSON.parse(
    goOutputSync(["mod", "edit", "-json", moduleFile], {
      cwd: path.dirname(moduleFile),
      env: { ...environmentOf(BUILD_ENVIRONMENT), GOWORK: "off" },
      quiet: true,
    })
  ) as { Module?: { Path?: unknown } };
  if (typeof metadata.Module?.Path !== "string" || metadata.Module.Path === "")
    throw new Error(`go mod edit -json of ${moduleFile} returned no Go module Path`);
  if (/\p{Cc}/u.test(metadata.Module.Path))
    throw new Error("Go module Path contains control bytes");
  return metadata.Module.Path;
}

/** A file's path through its directory's real path, not its own link: Bazel links each file of a staged tree, so a file's link can lead out of the tree that holds it. */
export function physicalFile(file: string): string {
  return path.join(realpathSync(path.dirname(file)), path.basename(file));
}

function containedRelative(root: string, directory: string): string {
  const relative = path.relative(root, directory);
  if (path.isAbsolute(relative) || relative === ".." || relative.startsWith(`..${path.sep}`))
    throw new Error(`${directory} is outside its Go module directory ${root}`);
  return relative;
}

export function goModuleFile(directory: string): string {
  const selected = goOutputSync(["env", "GOMOD"], {
    cwd: directory,
    env: { ...environmentOf(BUILD_ENVIRONMENT), GOWORK: "off" },
    quiet: true,
  }).trim();
  if (path.basename(selected) !== "go.mod" || !existsSync(selected))
    throw new Error(`${directory} has no owning go.mod`);
  const moduleFile = physicalFile(selected);
  containedRelative(path.dirname(moduleFile), realpathSync(directory));
  return moduleFile;
}

export function envoyImportPrefix(directory: string): string {
  const moduleFile = goModuleFile(directory);
  const relative = containedRelative(path.dirname(moduleFile), realpathSync(directory));
  return [modulePath(moduleFile), relative.split(path.sep).join("/")].filter(Boolean).join("/");
}

export function templateEnvoyImportPrefix(root: string): string {
  const repository = realpathSync(root);
  const nested = path.join(repository, "packages/envoy/go.mod");
  const selected = existsSync(nested) ? nested : path.join(repository, "go.mod");
  if (!existsSync(selected)) throw new Error(`${repository} has no Envoy module metadata`);
  const moduleFile = physicalFile(selected);
  containedRelative(repository, moduleFile);
  const relative = containedRelative(
    path.dirname(moduleFile),
    path.join(repository, "packages/envoy")
  );
  return [modulePath(moduleFile), relative.split(path.sep).join("/")].filter(Boolean).join("/");
}
