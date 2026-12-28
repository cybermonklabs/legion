import { afterEach, expect, test } from "bun:test";
import { closeSync, constants, openSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { STAND_IN_CREDENTIAL, stubDeviceLoginBroker } from "../../test/device-logins";
import { finishDeviceLogin, startDeviceLogin } from "../device-login";
import { DEVICE_LOGIN_FILE_VAR, deviceLoginPlace } from "../device-login-file";

const makeDirectory = temporaryDirectories("device-login-tester-path");

const stops: (() => void)[] = [];
const pipes: string[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
  for (const pipe of pipes.splice(0)) {
    try {
      closeSync(openSync(pipe, constants.O_WRONLY | constants.O_NONBLOCK));
    } catch {}
  }
});

function pipeAtTheLoginPath(): string {
  const dir = join(makeDirectory(), "legion");
  Bun.spawnSync(["mkdir", "-m", "700", "-p", dir]);
  const path = join(dir, "device-login.json");
  const made = Bun.spawnSync(["mkfifo", path]);
  if (made.exitCode !== 0) throw new Error(`mkfifo ${path} failed`);
  pipes.push(path);
  return path;
}

test("a named pipe at the login's path is refused before any code is asked for", async () => {
  const path = pipeAtTheLoginPath();
  const refusal = await deviceLoginPlace(path).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refusal).not.toBeNull();
  expect(refusal?.message).toContain(DEVICE_LOGIN_FILE_VAR);
});

test("an approved login whose path is a named pipe settles and names its credential", async () => {
  const stub = stubDeviceLoginBroker();
  stops.push(stub.stop);
  const path = pipeAtTheLoginPath();
  const started = await startDeviceLogin({
    brokerUrl: stub.url,
    person: "ada@example.com",
    host: "adas-laptop.local",
  });
  const settled = await finishDeviceLogin(started, { path, sleep: async () => {} }).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(settled).not.toBeNull();
  expect(settled?.message).toContain(STAND_IN_CREDENTIAL);
}, 10_000);
