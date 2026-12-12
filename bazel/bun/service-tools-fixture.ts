import assert from "node:assert/strict";
import {
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, resolve } from "node:path";

function required(name: string): string {
  const value = process.env[name];
  assert.ok(value, `${name} is required`);
  return value;
}

async function run(command: string[], cwd: string, env = process.env) {
  const child = Bun.spawn(command, { cwd, env, stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { stdout, stderr, code };
}

const phase = process.argv[2];
assert.ok(phase);
const stage = phase.split(":", 1)[0];
assert.ok(stage === "before" || stage === "command");
assert.equal(phase, `${stage}:${required("BUN_SERVICE_TOOL_SENTINEL")}`);
const temporary = required("TEST_TMPDIR");
const root = resolve(import.meta.dir, "../..");
const declaredGo = realpathSync(join(required("TEST_SRCDIR"), required("LEGION_TOOL_PATH")));
assert.equal(realpathSync(Bun.which("go") ?? "missing-go"), declaredGo);
assert.equal(process.env.GOROOT, dirname(dirname(declaredGo)));
assert.equal(process.env.GOPROXY, `file://${required("LEGION_GO_WORKSPACE_PROXY")}`);
assert.equal(process.env.GOTOOLCHAIN, "local");
assert.equal(process.env.GOENV, "off");
assert.equal(process.env.GOSUMDB, "off");
const moduleCache = required("GOMODCACHE");
assert.ok(moduleCache.startsWith(`${temporary}/`));
const goVersion = readFileSync(join(root, "go.work"), "utf8").match(/^go (\S+)$/m)?.[1];
const uuidVersion = readFileSync(join(root, "packages/envoy/go.mod"), "utf8").match(
  /^\s*github\.com\/google\/uuid\s+(\S+)$/m
)?.[1];
assert.ok(goVersion);
assert.ok(uuidVersion);
const work = mkdtempSync(join(temporary, `service-tools-${stage}-`));
writeFileSync(
  join(work, "go.mod"),
  `module example.com/service-tools\n\ngo ${goVersion}\n\nrequire github.com/google/uuid ${uuidVersion}\n`
);
copyFileSync(join(root, "packages/envoy/go.sum"), join(work, "go.sum"));
writeFileSync(
  join(work, "main.go"),
  String.raw`package main

import (
    "bufio"
    "encoding/json"
    "fmt"
    "io"
    "net"
    "net/url"
    "os"
    "runtime"
    "strconv"
    "strings"

    "github.com/google/uuid"
)

func check(err error) {
    if err != nil { panic(err) }
}

func main() {
    address, err := url.Parse(os.Getenv("LEGION_TEST_NATS_URL"))
    check(err)
    connection, err := net.Dial("tcp", address.Host)
    check(err)
    defer connection.Close()
    reader := bufio.NewReader(connection)
    info, err := reader.ReadString('\n')
    check(err)
    if !strings.HasPrefix(info, "INFO ") { panic(info) }
    var settings map[string]any
    check(json.Unmarshal([]byte(strings.TrimPrefix(info, "INFO ")), &settings))
    if settings["jetstream"] == true { panic("expected owned core-only NATS") }
    subject := "service.tools." + uuid.NewString()
    payload := os.Args[1]
    _, err = fmt.Fprintf(connection, "CONNECT {\"verbose\":false}\r\nSUB %s 1\r\nPUB %s %d\r\n%s\r\nPING\r\n", subject, subject, len(payload), payload)
    check(err)
    delivered := false
    for {
        line, err := reader.ReadString('\n')
        check(err)
        switch {
        case strings.HasPrefix(line, "MSG "):
            fields := strings.Fields(line)
            size, err := strconv.Atoi(fields[len(fields)-1])
            check(err)
            body := make([]byte, size+2)
            _, err = io.ReadFull(reader, body)
            check(err)
            if fields[1] != subject || string(body) != payload+"\r\n" { panic("wrong service delivery") }
            delivered = true
        case line == "PING\r\n":
            _, err = io.WriteString(connection, "PONG\r\n")
            check(err)
        case line == "PONG\r\n":
            if !delivered { panic("service did not deliver the published message") }
            check(json.NewEncoder(os.Stdout).Encode(map[string]string{
                "phase": payload,
                "version": runtime.Version(),
                "goroot": runtime.GOROOT(),
            }))
            return
        case strings.HasPrefix(line, "-ERR"):
            panic(line)
        }
    }
}
`
);
const binary = join(work, "service-client");
const build = ["go", "build", "-mod=readonly", "-o", binary, "."];
const refusingHost = join(work, "ambient-host");
mkdirSync(refusingHost);
writeFileSync(
  join(refusingHost, "go"),
  "#!/bin/sh\nprintf 'ambient host Go refuses compilation\\n' >&2\nexit 86\n",
  { mode: 0o755 }
);
const refused = await run(build, work, { ...process.env, GOWORK: "off", PATH: refusingHost });
assert.equal(refused.code, 86, refused.stderr);
assert.match(refused.stderr, /ambient host Go refuses compilation/);
const built = await run(build, work, { ...process.env, GOWORK: "off" });
assert.equal(built.code, 0, built.stderr);
const exercised = await run([binary, phase], work);
assert.equal(exercised.code, 0, exercised.stderr);
const result = JSON.parse(exercised.stdout);
assert.equal(result.phase, phase);
assert.equal(result.version, `go${goVersion}`);
assert.equal(result.goroot, dirname(dirname(declaredGo)));
writeFileSync(
  join(temporary, `service-tools-${stage}.json`),
  JSON.stringify({ ...result, compiler: declaredGo, proxy: process.env.GOPROXY, moduleCache })
);
