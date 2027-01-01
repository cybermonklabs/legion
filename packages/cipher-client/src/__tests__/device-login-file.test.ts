import { afterEach, expect, spyOn, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { once } from "node:events";
import { rmSync } from "node:fs";
import * as fs from "node:fs/promises";
import { chmod, mkdir, readdir, stat } from "node:fs/promises";
import { createServer } from "node:net";
import * as os from "node:os";
import { basename, dirname, join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  STAND_IN_CREDENTIAL,
  stubDeviceLoginBroker,
  writeDeviceLoginFile,
} from "../../test/device-logins";
import {
  type DeviceAuthorization,
  finishDeviceLogin,
  type KeptDeviceLogin,
  startDeviceLogin,
} from "../device-login";
import {
  type DeviceLogin,
  DeviceLoginLockLostError,
  deviceLoginPlace,
  KeptCopyError,
  readDeviceLogin,
  saveDeviceLogin,
} from "../device-login-file";
import { DEVICE_LOGIN_STALE_LOCK_MS } from "../device-login-lock";
import { DEVICE_LOGIN_COMMAND } from "../token-errors";

const PERSON = "ada@example.com";
const HOST = "adas-laptop.local";

const makeDirectory = temporaryDirectories("device-login-file");

const stops: (() => void)[] = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

function broker(options: Parameters<typeof stubDeviceLoginBroker>[0] = {}) {
  const stub = stubDeviceLoginBroker(options);
  stops.push(stub.stop);
  return stub;
}

function loginPath(): string {
  return join(makeDirectory(), "legion", "device-login.json");
}

const noSleep = async (): Promise<void> => {};

function failRenames(fails: (from: string, to: string) => boolean) {
  const real = fs.rename;
  return spyOn(fs, "rename").mockImplementation((async (
    from: Parameters<typeof fs.rename>[0],
    to: Parameters<typeof fs.rename>[1]
  ) => {
    if (fails(String(from), String(to))) {
      throw Object.assign(new Error("refused"), { code: "EIO" });
    }
    return await real(from, to);
  }) as typeof fs.rename);
}

async function finish(started: DeviceAuthorization, path: string) {
  return await finishDeviceLogin(started, { path, sleep: noSleep }).catch(
    (error: unknown) => error as Error
  );
}

async function leftBeside(path: string) {
  const names = await readdir(dirname(path));
  return {
    names,
    kept: names.filter((name) => /^device-login\.json\.kept-[0-9a-f-]{36}$/.test(name)),
    temporary: names.filter((name) => name.endsWith(".tmp")),
  };
}

test("a machine with no login file is told to log in", async () => {
  const refusal = await readDeviceLogin(loginPath()).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refusal?.message).toContain("this machine has no device login");
  expect(refusal?.message).toContain(`log this machine in with: ${DEVICE_LOGIN_COMMAND}`);
});

test("the access token's life is saved beside it and read back, and a login with no access token keeps none", async () => {
  const stub = broker();
  const path = loginPath();
  await writeDeviceLoginFile(path, stub.url, {
    access_token: fixtureSecret("access"),
    access_expires_at: new Date(Date.now() + 302_000).toISOString(),
  });
  const login = await readDeviceLogin(path);
  await saveDeviceLogin(path, { ...login, accessLifeSeconds: 302 }, async () => true);
  const file = JSON.parse(await fs.readFile(path, "utf8")) as Record<string, unknown>;
  expect(file.access_life_seconds).toBe(302);
  expect((await readDeviceLogin(path)).accessLifeSeconds).toBe(302);
  await saveDeviceLogin(
    path,
    { ...login, accessToken: "", accessExpiresAt: null, accessLifeSeconds: 302 },
    async () => true
  );
  const bare = JSON.parse(await fs.readFile(path, "utf8")) as Record<string, unknown>;
  expect(Object.hasOwn(bare, "access_life_seconds")).toBe(false);
});

test.each([
  ["no member, as an older build writes the file", undefined],
  ['the string "302"', "302"],
  ["302.5, no whole number", 302.5],
  ["0", 0],
  ["-1", -1],
  ["null", null],
] as const)("an access token's life kept as %s is read as none", async (_, kept) => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1", {
    access_token: fixtureSecret("access"),
    access_expires_at: new Date(Date.now() + 302_000).toISOString(),
    access_life_seconds: kept,
  });
  expect((await readDeviceLogin(path)).accessLifeSeconds).toBeNull();
});

test("a login directory others may write is refused, as a file others may read is", async () => {
  const stub = broker();
  const path = loginPath();
  await writeDeviceLoginFile(path, stub.url);
  await chmod(dirname(path), 0o775);
  const refused = await readDeviceLogin(path).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refused?.message).toContain("mode 0775");
  expect(refused?.message).toContain("chmod 700");

  const fresh = join(makeDirectory(), "open", "device-login.json");
  await mkdir(dirname(fresh));
  await chmod(dirname(fresh), 0o777);
  const started = await startDeviceLogin({ brokerUrl: stub.url, person: PERSON, host: HOST });
  const unsaved = await finishDeviceLogin(started, { path: fresh, sleep: noSleep }).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(unsaved?.message).toContain("chmod 700");
  expect(await stat(fresh).catch(() => null)).toBeNull();

  await chmod(dirname(path), 0o755);
  expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
});

test("a login path that is not a regular file is refused before it is read", async () => {
  const pipe = loginPath();
  await mkdir(dirname(pipe), { recursive: true, mode: 0o700 });
  expect(Bun.spawnSync(["mkfifo", pipe]).exitCode).toBe(0);
  const linked = join(dirname(pipe), "linked.json");
  await fs.symlink(pipe, linked);
  for (const path of [pipe, linked]) {
    const refused = await readDeviceLogin(path).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(refused?.message, path).toContain("is a named pipe, not a regular file");
    expect(refused?.message, path).not.toContain(dirname(pipe));
  }
});

test("a login file swapped for a named pipe after it is looked at is never waited on", async () => {
  const stub = broker();
  const path = loginPath();
  await writeDeviceLoginFile(path, stub.url);
  let swapped = false;
  const swap = () => {
    if (swapped) return;
    swapped = true;
    rmSync(path);
    expect(Bun.spawnSync(["mkfifo", path]).exitCode).toBe(0);
  };
  const realStat = fs.stat;
  const realOpen = fs.open;
  const stats = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof fs.stat>
  ) => {
    const info = await realStat(...args);
    if (String(args[0]) === path) swap();
    return info;
  }) as typeof fs.stat);
  const opens = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    const handle = await realOpen(...args);
    if (String(args[0]) === path) swap();
    return handle;
  }) as typeof fs.open);
  let read: DeviceLogin | Error;
  try {
    read = await readDeviceLogin(path).catch((error: unknown) => error as Error);
  } finally {
    stats.mockRestore();
    opens.mockRestore();
  }
  expect(swapped).toBe(true);
  expect(read).not.toBeInstanceOf(Error);
  expect((read as DeviceLogin).credentialId).toBe(STAND_IN_CREDENTIAL);
}, 10_000);

test("a login in a directory others may write is refused before its file is opened", async () => {
  const path = loginPath();
  await mkdir(dirname(path), { recursive: true });
  await chmod(dirname(path), 0o777);
  expect(Bun.spawnSync(["mkfifo", path]).exitCode).toBe(0);
  const opened: string[] = [];
  const realOpen = fs.open;
  const opens = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    opened.push(String(args[0]));
    return await realOpen(...args);
  }) as typeof fs.open);
  let refused: Error | null;
  try {
    refused = await readDeviceLogin(path).then(
      () => null,
      (error: unknown) => error as Error
    );
  } finally {
    opens.mockRestore();
  }
  expect(refused?.message).toContain("mode 0777");
  expect(refused?.message).toContain("chmod 700");
  expect(opened).not.toContain(path);
});

function watchOpensAndLooks() {
  const opened: string[] = [];
  const looked: string[] = [];
  const realOpen = fs.open;
  const opens = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    opened.push(String(args[0]));
    return await realOpen(...args);
  }) as typeof fs.open);
  const realStat = fs.stat;
  const stats = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof fs.stat>
  ) => {
    looked.push(String(args[0]));
    return await realStat(...args);
  }) as typeof fs.stat);
  const realLstat = fs.lstat;
  const lstats = spyOn(fs, "lstat").mockImplementation((async (
    ...args: Parameters<typeof fs.lstat>
  ) => {
    looked.push(String(args[0]));
    return await realLstat(...args);
  }) as typeof fs.lstat);
  return {
    opened,
    looked,
    clear: () => {
      opened.length = 0;
      looked.length = 0;
    },
    restore: () => {
      opens.mockRestore();
      stats.mockRestore();
      lstats.mockRestore();
    },
  };
}

test("a login reached through a link into a directory others may write is refused before it is opened", async () => {
  const stub = broker();
  const path = loginPath();
  await mkdir(dirname(path), { recursive: true, mode: 0o700 });
  const target = join(makeDirectory(), "shared", "device-login.json");
  await writeDeviceLoginFile(target, stub.url);
  await fs.symlink(target, path);
  const watch = watchOpensAndLooks();
  const { opened, looked } = watch;
  try {
    for (const mode of [0o777, 0o770]) {
      await chmod(dirname(target), mode);
      const refused = await readDeviceLogin(path).then(
        () => null,
        (error: unknown) => error as Error
      );
      expect(refused?.message).toContain(`mode ${mode.toString(8).padStart(4, "0")}`);
      expect(refused?.message).toContain("links to");
      expect(refused?.message).toContain("chmod 700");
      expect(refused?.message).not.toContain(dirname(target));
      expect(opened).not.toContain(target);
      expect(looked).not.toContain(target);
    }
    expect(opened).not.toContain(path);
    await chmod(dirname(target), 0o755);
    expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
    expect(opened).toContain(path);
    const hop = join(dirname(dirname(path)), "hop");
    await mkdir(hop, { mode: 0o700 });
    await fs.symlink(target, join(hop, "next.json"));
    await fs.rm(path);
    await fs.symlink(join("..", "hop", "next.json"), path);
    await chmod(dirname(target), 0o777);
    watch.clear();
    const chained = await readDeviceLogin(path).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(chained?.message).toContain("mode 0777");
    expect(chained?.message).toContain("links to");
    expect(opened).not.toContain(target);
    expect(looked).not.toContain(target);
    expect(looked.some((at) => at.endsWith(join("hop", "next.json")))).toBe(true);
    await chmod(dirname(target), 0o755);
    expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
  } finally {
    watch.restore();
  }
});

test("a login reached through a link in a directory others may write is refused before it is opened", async () => {
  const stub = broker();
  const path = loginPath();
  await mkdir(dirname(path), { recursive: true, mode: 0o700 });
  const middle = join(makeDirectory(), "middle", "device-login.json");
  await mkdir(dirname(middle), { mode: 0o700 });
  const target = join(makeDirectory(), "real", "device-login.json");
  await writeDeviceLoginFile(target, stub.url);
  await fs.symlink(target, middle);
  await fs.symlink(middle, path);
  const watch = watchOpensAndLooks();
  const { opened, looked } = watch;
  try {
    await chmod(dirname(middle), 0o777);
    const refused = await readDeviceLogin(path).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(refused?.message).toContain("mode 0777");
    expect(refused?.message).toContain("links to");
    expect(refused?.message).toContain("chmod 700");
    expect(refused?.message).not.toContain(dirname(middle));
    for (const at of [path, middle, target]) expect(opened).not.toContain(at);
    for (const at of [middle, target]) expect(looked).not.toContain(at);
    await chmod(dirname(middle), 0o755);
    expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
    expect(opened).toContain(path);
    expect(looked).toContain(middle);
  } finally {
    watch.restore();
  }
});

async function throughADirectoryLink(broker: string) {
  const base = makeDirectory();
  const shared = join(base, "shared");
  await mkdir(shared, { mode: 0o700 });
  const login = join(base, "real", "device-login.json");
  await writeDeviceLoginFile(login, broker);
  await fs.symlink(dirname(login), join(shared, "sub"));
  const underTheLink = join(shared, "sub", "device-login.json");
  const own = join(base, "own");
  await mkdir(own, { mode: 0o700 });
  const toTheLink = join(own, "device-login.json");
  await fs.symlink(underTheLink, toTheLink);
  return { shared, login, settings: [underTheLink, toTheLink] };
}

test("a login reached through a directory link in a directory others may write is refused before it is opened", async () => {
  const stub = broker();
  const { shared, login, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o777);
  const watch = watchOpensAndLooks();
  try {
    for (const setting of settings) {
      const refused = await readDeviceLogin(setting).then(
        () => null,
        (error: unknown) => error as Error
      );
      expect(refused?.message, setting).toContain("mode 0777");
      expect(refused?.message, setting).toContain("on the way to");
      expect(refused?.message, setting).not.toContain(shared);
    }
    for (const at of [...settings, login]) expect(watch.opened).not.toContain(at);
    await chmod(shared, 0o755);
    for (const setting of settings) {
      expect((await readDeviceLogin(setting)).credentialId).toBe(STAND_IN_CREDENTIAL);
    }
    expect(watch.opened).toContain(settings[0]);
  } finally {
    watch.restore();
  }
});

test("a directory on the way to the login that neither this user nor root owns is refused", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o755);
  const reached = await fs.realpath(shared);
  const other = (process.getuid?.() ?? 0) + 4242;
  const realLstat = fs.lstat;
  const lstats = spyOn(fs, "lstat").mockImplementation((async (
    ...args: Parameters<typeof fs.lstat>
  ) => {
    const info = await realLstat(...args);
    if (String(args[0]) !== reached) return info;
    return new Proxy(info, {
      get: (seen, key) => (key === "uid" ? other : Reflect.get(seen, key)),
    });
  }) as typeof fs.lstat);
  try {
    for (const setting of settings) {
      const refused = await readDeviceLogin(setting).then(
        () => null,
        (error: unknown) => error as Error
      );
      expect(refused?.message, setting).toContain(`owned by uid ${other}, neither this user`);
      expect(refused?.message, setting).toContain("on the way to");
    }
  } finally {
    lstats.mockRestore();
  }
  for (const setting of settings) {
    expect((await readDeviceLogin(setting)).credentialId).toBe(STAND_IN_CREDENTIAL);
  }
});

test("a directory others may write with the sticky bit, as /tmp is, is no refusal on the way to the login", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o1777);
  for (const setting of settings) {
    expect((await readDeviceLogin(setting)).credentialId).toBe(STAND_IN_CREDENTIAL);
  }
});

test("a link on the way that another user owns is refused, in a sticky directory too", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o1777);
  const link = join(await fs.realpath(shared), "sub");
  const other = (process.getuid?.() ?? 0) + 4242;
  const realLstat = fs.lstat;
  const lstats = spyOn(fs, "lstat").mockImplementation((async (
    ...args: Parameters<typeof fs.lstat>
  ) => {
    const info = await realLstat(...args);
    if (String(args[0]) !== link) return info;
    return new Proxy(info, {
      get: (seen, key) => (key === "uid" ? other : Reflect.get(seen, key)),
    });
  }) as typeof fs.lstat);
  try {
    for (const setting of settings) {
      const refused = await readDeviceLogin(setting).then(
        () => null,
        (error: unknown) => error as Error
      );
      expect(refused?.message, setting).toContain(`a link on the way to`);
      expect(refused?.message, setting).toContain(`owned by uid ${other}, neither this user`);
    }
  } finally {
    lstats.mockRestore();
  }
  for (const setting of settings) {
    expect((await readDeviceLogin(setting)).credentialId).toBe(STAND_IN_CREDENTIAL);
  }
});

test("a link on the way whose readlink keeps failing as replaced stops at the bound of links", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o755);
  const link = join(await fs.realpath(shared), "sub");
  let reads = 0;
  const realReadlink = fs.readlink;
  const readlinks = spyOn(fs, "readlink").mockImplementation((async (
    ...args: Parameters<typeof fs.readlink>
  ) => {
    if (String(args[0]) === link && reads < 100) {
      reads += 1;
      throw Object.assign(new Error("not a link"), { code: "EINVAL" });
    }
    return await realReadlink(...args);
  }) as typeof fs.readlink);
  let refused: Error | null;
  try {
    refused = await readDeviceLogin(settings[0] ?? "").then(
      () => null,
      (error: unknown) => error as Error
    );
  } finally {
    readlinks.mockRestore();
  }
  expect(refused?.message).toContain("is a loop of links, not a regular file");
  expect(reads).toBe(40);
});

function usersAndGroups(
  gid: number,
  more: { passwd?: string; group?: string; home?: string } = {}
) {
  const me = process.getuid?.() ?? 0;
  return {
    "/etc/passwd": `me:x:${me}:${gid}::${more.home ?? "/home/me"}:/bin/sh\nother:x:${me + 4242}:${gid + 4243}::/home/other:/bin/sh\n${more.passwd ?? ""}`,
    "/etc/group": `me:x:${gid}:\nother:x:${gid + 4243}:\n${more.group ?? ""}`,
  };
}

test("a directory on the way that this user's private group may write, as a Legion pod's /legion is, is no refusal", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o2775);
  const { gid } = await stat(shared);
  const files = readsSystemFiles(usersAndGroups(gid));
  try {
    for (const setting of settings) {
      expect((await readDeviceLogin(setting)).credentialId).toBe(STAND_IN_CREDENTIAL);
    }
  } finally {
    files.restore();
  }
  expect(files.reads()).toBeGreaterThan(0);
});

test("the users, the groups and the uid map are read once while they stay as they are, and again once one changes", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o2775);
  const { gid } = await stat(shared);
  const owners = lstatReports({ uid: 65534 }, [await fs.realpath(shared)]);
  const files = readsSystemFiles({
    ...usersAndGroups(gid),
    "/proc/self/uid_map": "         0       1000          1\n",
    "/proc/sys/kernel/overflowuid": "65534\n",
  });
  try {
    for (const setting of settings) {
      expect((await readDeviceLogin(setting)).credentialId).toBe(STAND_IN_CREDENTIAL);
    }
    for (const at of [
      "/etc/passwd",
      "/etc/group",
      "/proc/self/uid_map",
      "/proc/sys/kernel/overflowuid",
    ]) {
      expect(files.reads(at), at).toBe(1);
    }
    for (const setting of settings) {
      expect((await readDeviceLogin(setting)).credentialId).toBe(STAND_IN_CREDENTIAL);
    }
    expect(files.reads()).toBe(4);
    files.change("/etc/group", `me:x:${gid}:other\nother:x:${gid + 4243}:\n`);
    const refused = await readDeviceLogin(settings[0] ?? "").then(
      () => null,
      (error: unknown) => (error as Error).message
    );
    expect(refused).toContain(`mode 2775, and its group, gid ${gid}`);
    expect(files.reads("/etc/group")).toBe(2);
    expect(files.reads()).toBe(5);
  } finally {
    files.restore();
    owners.restore();
  }
});

async function readWithGroup(
  settings: readonly string[],
  shared: string,
  gid: number,
  files: Readonly<Record<string, string | null>>
): Promise<(string | null)[]> {
  const groups = lstatReports({ gid }, [await fs.realpath(shared)]);
  const reads = readsSystemFiles(files);
  try {
    const refusals: (string | null)[] = [];
    for (const setting of settings) {
      refusals.push(
        await readDeviceLogin(setting).then(
          () => null,
          (error: unknown) => (error as Error).message
        )
      );
    }
    return refusals;
  } finally {
    groups.restore();
    reads.restore();
  }
}

test("a directory on the way that its group may write is refused where the group lists a member other than this user", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o775);
  const { gid } = await stat(shared);
  const team = gid + 4244;
  for (const refusal of await readWithGroup(
    settings,
    shared,
    team,
    usersAndGroups(gid, { group: `team:x:${team}:me,other\n` })
  )) {
    expect(refusal).toContain(`mode 0775, and its group, gid ${team}`);
    expect(refusal).toContain("on the way to");
  }
  expect(
    await readWithGroup(
      settings,
      shared,
      team,
      usersAndGroups(gid, { group: `team:x:${team}:me\n` })
    )
  ).toEqual([null, null]);
});

test("a directory on the way that its group may write is refused where the group is another user's primary group", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o775);
  const { gid } = await stat(shared);
  const team = gid + 4244;
  const intruder = (process.getuid?.() ?? 0) + 4245;
  for (const refusal of await readWithGroup(
    settings,
    shared,
    team,
    usersAndGroups(gid, {
      passwd: `intruder:x:${intruder}:${team}::/home/intruder:/bin/sh\n`,
      group: `team:x:${team}:me\n`,
    })
  )) {
    expect(refusal).toContain(`mode 0775, and its group, gid ${team}`);
    expect(refusal).toContain("on the way to");
  }
  expect(
    await readWithGroup(
      settings,
      shared,
      team,
      usersAndGroups(gid, {
        passwd: `intruder:x:${intruder}:${intruder}::/home/intruder:/bin/sh\n`,
        group: `team:x:${team}:me\n`,
      })
    )
  ).toEqual([null, null]);
});

// If this test fails because it is brittle, delete it.
test("a directory on the way that its group may write is refused where the users or groups cannot be read, or its group is unknown or has no member", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o2775);
  const { gid } = await stat(shared);
  const team = gid + 4244;
  const known = usersAndGroups(gid, { group: `team:x:${team}:me\n` });
  const nis = (process.getuid?.() ?? 0) + 4246;
  for (const [files, why] of [
    [{ ...known, "/etc/group": null }, "/etc/group refused"],
    [{ ...known, "/etc/passwd": null }, "/etc/passwd refused"],
    [
      { ...usersAndGroups(team), "/etc/group": usersAndGroups(gid)["/etc/group"] },
      "team, this user's primary group, not in /etc/group",
    ],
    [usersAndGroups(gid, { group: `team:x:${team}:\n` }), "team has no member"],
    [
      usersAndGroups(gid, { passwd: `+:x:${nis}:${nis}:::\n`, group: `team:x:${team}:me\n` }),
      "a NIS line in /etc/passwd",
    ],
  ] as const) {
    for (const refusal of await readWithGroup(settings, shared, team, files)) {
      expect(refusal, why).toMatch(/mode 2775, and its group, gid \d+, is not one/);
      expect(refusal, why).toContain("on the way to");
    }
  }
  expect(await readWithGroup(settings, shared, team, known)).toEqual([null, null]);
});

test("a directory others may write inside an absolute link's target is refused", async () => {
  const stub = broker();
  const base = makeDirectory();
  const open = join(base, "open");
  const login = join(open, "inner", "device-login.json");
  await writeDeviceLoginFile(login, stub.url);
  const own = join(base, "own");
  await mkdir(own, { mode: 0o700 });
  await fs.symlink(dirname(login), join(own, "hop"));
  await chmod(open, 0o777);
  const path = join(own, "hop", "device-login.json");
  const refused = await readDeviceLogin(path).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refused?.message).toContain("mode 0777");
  expect(refused?.message).toContain("on the way to");
  await chmod(open, 0o755);
  expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
});

test("a link on the way that root owns is no refusal", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o755);
  const link = join(await fs.realpath(shared), "sub");
  let lookedAt = 0;
  const realLstat = fs.lstat;
  const lstats = spyOn(fs, "lstat").mockImplementation((async (
    ...args: Parameters<typeof fs.lstat>
  ) => {
    const info = await realLstat(...args);
    if (String(args[0]) !== link) return info;
    lookedAt += 1;
    return new Proxy(info, {
      get: (seen, key) => (key === "uid" ? 0 : Reflect.get(seen, key)),
    });
  }) as typeof fs.lstat);
  try {
    for (const setting of settings) {
      expect((await readDeviceLogin(setting)).credentialId).toBe(STAND_IN_CREDENTIAL);
    }
  } finally {
    lstats.mockRestore();
  }
  expect(lookedAt).toBeGreaterThan(0);
});

function lstatReports(
  reports: { readonly uid?: number; readonly gid?: number },
  at: readonly string[]
) {
  const realLstat = fs.lstat;
  const lstats = spyOn(fs, "lstat").mockImplementation((async (
    ...args: Parameters<typeof fs.lstat>
  ) => {
    const info = await realLstat(...args);
    if (!at.includes(String(args[0]))) return info;
    return new Proxy(info, {
      get: (seen, key) =>
        key === "uid" && reports.uid !== undefined
          ? reports.uid
          : key === "gid" && reports.gid !== undefined
            ? reports.gid
            : Reflect.get(seen, key),
    });
  }) as typeof fs.lstat);
  return { restore: () => lstats.mockRestore() };
}

let systemFileChange = 0;

function readsSystemFiles(given: Readonly<Record<string, string | null>>) {
  const files = new Map(
    Object.entries(given).map(([at, text]) => [at, { text, change: ++systemFileChange }])
  );
  const reads = new Map<string, number>();
  const refused = () => Object.assign(new Error("refused"), { code: "EACCES" });
  const realOpen = fs.open;
  const openSpy = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    const at = String(args[0]);
    const file = files.get(at);
    if (file === undefined) return await realOpen(...args);
    reads.set(at, (reads.get(at) ?? 0) + 1);
    if (file.text === null) throw refused();
    let left = Buffer.from(file.text);
    return {
      stat: async () => ({ isFile: () => true, isDirectory: () => false }),
      read: async (buffer: Buffer, offset: number) => {
        const bytesRead = left.copy(buffer, offset);
        left = left.subarray(bytesRead);
        return { bytesRead, buffer };
      },
      close: async () => {},
    } as unknown as fs.FileHandle;
  }) as typeof fs.open);
  const realStat = fs.stat;
  const statSpy = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof fs.stat>
  ) => {
    const file = files.get(String(args[0]));
    if (file === undefined) return await realStat(...args);
    if (file.text === null) throw refused();
    const { change } = file;
    return { dev: -1, ino: change, size: file.text.length, mtimeMs: change, ctimeMs: change };
  }) as typeof fs.stat);
  return {
    change: (at: string, text: string) => files.set(at, { text, change: ++systemFileChange }),
    reads: (at?: string) =>
      at === undefined
        ? [...reads.values()].reduce((sum, count) => sum + count, 0)
        : (reads.get(at) ?? 0),
    restore: () => {
      openSpy.mockRestore();
      statSpy.mockRestore();
    },
  };
}

function readsUidMap(uidMap: string) {
  return readsSystemFiles({
    "/proc/self/uid_map": uidMap,
    "/proc/sys/kernel/overflowuid": "65534\n",
  });
}

function homeIs(home: string) {
  const realUserInfo = os.userInfo;
  const spy = spyOn(os, "userInfo").mockImplementation(((
    ...args: Parameters<typeof os.userInfo>
  ) => ({ ...realUserInfo(...args), homedir: home })) as typeof os.userInfo);
  return { restore: () => spy.mockRestore() };
}

test("in a user namespace other than the first, a directory on the way the overflow uid owns is root's", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o755);
  const owners = lstatReports({ uid: 65534 }, [await fs.realpath(shared)]);
  const namespace = readsUidMap("         0       1000          1\n");
  try {
    for (const setting of settings) {
      expect((await readDeviceLogin(setting)).credentialId).toBe(STAND_IN_CREDENTIAL);
    }
  } finally {
    owners.restore();
    namespace.restore();
  }
});

test("in the first user namespace, a directory on the way the overflow uid owns is refused", async () => {
  const stub = broker();
  const { shared, settings } = await throughADirectoryLink(stub.url);
  await chmod(shared, 0o755);
  const owners = lstatReports({ uid: 65534 }, [await fs.realpath(shared)]);
  const namespace = readsUidMap("         0          0 4294967295\n");
  try {
    for (const setting of settings) {
      const refused = await readDeviceLogin(setting).then(
        () => null,
        (error: unknown) => error as Error
      );
      expect(refused?.message, setting).toContain("owned by uid 65534, neither this user");
    }
  } finally {
    owners.restore();
    namespace.restore();
  }
});

test("a login under the home directory is read whoever owns the directories above it", async () => {
  const stub = broker();
  const base = makeDirectory();
  const home = join(base, "home");
  const elsewhere = join(base, "elsewhere");
  const path = join(home, ".config", "legion", "device-login.json");
  await writeDeviceLoginFile(path, stub.url);
  const other = (process.getuid?.() ?? 0) + 4242;
  const gid = process.getgid?.() ?? 0;
  const owners = lstatReports({ uid: other }, [await fs.realpath(base)]);
  const files = readsSystemFiles(usersAndGroups(gid, { home }));
  try {
    const user = homeIs(elsewhere);
    try {
      expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
    } finally {
      user.restore();
    }
    files.change("/etc/passwd", usersAndGroups(gid, { home: elsewhere })["/etc/passwd"]);
    const atHome = homeIs(home);
    try {
      const refused = await readDeviceLogin(path).then(
        () => null,
        (error: unknown) => error as Error
      );
      expect(refused?.message).toContain(`owned by uid ${other}, neither this user`);
    } finally {
      atHome.restore();
    }
  } finally {
    files.restore();
    owners.restore();
  }
});

test("where /etc/passwd names no user of this uid, the home directory is the one os.userInfo() answers", async () => {
  const stub = broker();
  const base = makeDirectory();
  const home = join(base, "home");
  const path = join(home, ".config", "legion", "device-login.json");
  await writeDeviceLoginFile(path, stub.url);
  const other = (process.getuid?.() ?? 0) + 4242;
  const gid = process.getgid?.() ?? 0;
  const owners = lstatReports({ uid: other }, [await fs.realpath(base)]);
  const files = readsSystemFiles({
    "/etc/passwd": `other:x:${other}:${gid + 4243}::/home/other:/bin/sh\n`,
    "/etc/group": usersAndGroups(gid)["/etc/group"],
  });
  try {
    const user = homeIs(home);
    try {
      expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
    } finally {
      user.restore();
    }
    const elsewhere = homeIs(join(base, "elsewhere"));
    try {
      const refused = await readDeviceLogin(path).then(
        () => null,
        (error: unknown) => error as Error
      );
      expect(refused?.message).toContain("on the way to");
    } finally {
      elsewhere.restore();
    }
  } finally {
    files.restore();
    owners.restore();
  }
});

test("the home directory itself is on the way to a login under it", async () => {
  const stub = broker();
  const home = join(makeDirectory(), "home");
  const path = join(home, ".config", "legion", "device-login.json");
  await writeDeviceLoginFile(path, stub.url);
  const files = readsSystemFiles(usersAndGroups(process.getgid?.() ?? 0, { home }));
  try {
    await chmod(home, 0o777);
    const refused = await readDeviceLogin(path).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(refused?.message).toContain("mode 0777");
    expect(refused?.message).toContain("on the way to");
    await chmod(home, 0o755);
    expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
  } finally {
    files.restore();
  }
});

test("a relative link in a directory reached through a link climbs from where the link really is", async () => {
  const stub = broker();
  const base = makeDirectory();
  const real = join(base, "deep", "legion");
  await mkdir(real, { recursive: true, mode: 0o700 });
  const target = join(base, "deep", "hop", "next.json");
  await writeDeviceLoginFile(target, stub.url);
  await fs.symlink(real, join(base, "legion"));
  const path = join(base, "legion", "device-login.json");
  await fs.symlink(join("..", "hop", "next.json"), path);
  expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
  await chmod(dirname(target), 0o777);
  const refused = await readDeviceLogin(path).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refused?.message).toContain("mode 0777");
  expect(refused?.message).toContain("links to");
});

// If this test fails because it is brittle, delete it.
test("a link a save replaced between its lstat and its readlink is read as what is there now", async () => {
  const stub = broker();
  const path = loginPath();
  await mkdir(dirname(path), { recursive: true, mode: 0o700 });
  const target = join(dirname(path), "saved.json");
  await writeDeviceLoginFile(target, stub.url);
  await fs.symlink(target, path);
  let reads = 0;
  const realReadlink = fs.readlink;
  const readlinks = spyOn(fs, "readlink").mockImplementation((async (
    ...args: Parameters<typeof fs.readlink>
  ) => {
    reads += 1;
    if (reads === 1) throw Object.assign(new Error("not a link"), { code: "EINVAL" });
    return await realReadlink(...args);
  }) as typeof fs.readlink);
  try {
    expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
  } finally {
    readlinks.mockRestore();
  }
  expect(reads).toBe(1);
});

const SAVER = `
const { readFileSync, renameSync, writeFileSync, writeSync } = require("node:fs");
const path = process.env.SAVED_LOGIN;
const login = readFileSync(path);
writeSync(1, "saving\\n");
for (;;) {
  writeFileSync(path + ".saving", login, { mode: 0o600 });
  renameSync(path + ".saving", path);
}
`;

test("a login read while another process saves it over and over is never refused", async () => {
  const SAVES_SEEN = 500;
  const stub = broker();
  const path = loginPath();
  await writeDeviceLoginFile(path, stub.url);
  const saver = Bun.spawn([process.execPath, "-e", SAVER], {
    env: { ...process.env, SAVED_LOGIN: path },
    stdout: "pipe",
    stderr: "inherit",
  });
  const refusals: string[] = [];
  let saves = 0;
  try {
    const said = saver.stdout.getReader();
    let heard = "";
    while (!heard.includes("saving")) {
      const { value, done } = await said.read();
      if (done) throw new Error(`the saver ended before it saved: ${heard}`);
      heard += new TextDecoder().decode(value);
    }
    let before = (await stat(path)).ino;
    while (saves < SAVES_SEEN) {
      if (saver.exitCode !== null) throw new Error(`the saver ended: exit ${saver.exitCode}`);
      await readDeviceLogin(path).catch((error: unknown) => {
        refusals.push(error instanceof Error ? error.message : String(error));
      });
      const after = (await stat(path)).ino;
      if (after !== before) saves += 1;
      before = after;
    }
  } finally {
    saver.kill();
    await saver.exited;
  }
  expect(saves).toBe(SAVES_SEEN);
  expect(refusals).toEqual([]);
}, 120_000);

test("a login path no open can read is refused in words, not a bare code", async () => {
  const dir = dirname(loginPath());
  await mkdir(dir, { recursive: true, mode: 0o700 });
  const socket = join(dir, "socket.json");
  const server = createServer().listen(socket);
  await once(server, "listening");
  const loop = join(dir, "loop.json");
  await fs.symlink(join(dir, "back.json"), loop);
  await fs.symlink(loop, join(dir, "back.json"));
  const file = join(dir, "a-file");
  await fs.writeFile(file, "", { mode: 0o600 });
  try {
    for (const [path, words] of [
      [socket, "is a socket or a device, not a regular file"],
      [loop, "is a loop of links, not a regular file"],
      [join(file, "device-login.json"), "has a file, not a directory, in its path"],
    ] as const) {
      const refused = await readDeviceLogin(path).then(
        () => null,
        (error: unknown) => error as Error
      );
      expect(refused?.message, path).toContain(words);
      expect(refused?.message, path).not.toMatch(/: E[A-Z]+$/);
      expect(refused?.message, path).not.toContain(dir);
    }
    const placed = await deviceLoginPlace(loop).then(
      () => null,
      (error: unknown) => error as Error
    );
    expect(placed?.message).toContain("is a loop of links, not a regular file");
  } finally {
    const { promise: closed, resolve, reject } = Promise.withResolvers<void>();
    server.close((error) => (error ? reject(error) : resolve()));
    await closed;
  }
});

test("a login file over 64 KiB is refused before it is read", async () => {
  const stub = broker();
  const path = loginPath();
  await writeDeviceLoginFile(path, stub.url);
  const login = await fs.readFile(path, "utf8");
  await fs.writeFile(path, login.padEnd(64 * 1024));
  expect((await readDeviceLogin(path)).credentialId).toBe(STAND_IN_CREDENTIAL);
  await fs.writeFile(path, login.padEnd(64 * 1024 + 1));
  const refused = await readDeviceLogin(path).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refused?.message).toContain("over 64 KiB");
  expect(refused?.message).not.toContain(dirname(path));
});

test("an approved login whose save fails once it is written keeps a whole copy, and names it", async () => {
  const stub = broker({ credentialId: "cred-unsaved-1" });
  const path = loginPath();
  const started = await startDeviceLogin({ brokerUrl: stub.url, person: PERSON, host: HOST });
  const renames = failRenames((_, to) => to === path);
  let unsaved: KeptDeviceLogin | Error;
  try {
    unsaved = await finish(started, path);
  } finally {
    renames.mockRestore();
  }
  expect(unsaved).toBeInstanceOf(Error);
  const message = (unsaved as Error).message;
  expect(message).toContain("cred-unsaved-1");
  expect(message).toContain("EIO");
  expect(message).toContain("needs no revoke");
  expect(message).toContain(
    `delete it, since it holds the login's key and refresh token, and revoke the credential in Machine logins on ${stub.url}/credentials/machine`
  );
  expect(message).not.toContain(dirname(path));
  const left = await leftBeside(path);
  expect(left.kept, left.names.join(", ")).toHaveLength(1);
  const copy = join(dirname(path), left.kept[0] ?? "");
  expect(message).toContain(copy.slice(path.length));
  expect((await stat(copy)).mode & 0o777).toBe(0o600);
  expect((await readDeviceLogin(copy)).credentialId).toBe("cred-unsaved-1");
  expect(left.temporary).toEqual([]);
  expect(await stat(path).catch(() => null)).toBeNull();
});

// If this test fails because it is brittle, delete it.
test("an approved login whose lock was lost during its save keeps a whole copy, and says why", async () => {
  for (const keptCopyFails of [false, true]) {
    const stub = broker({ credentialId: "cred-lost-1" });
    const path = loginPath();
    const lock = `${path}.lock`;
    const started = await startDeviceLogin({ brokerUrl: stub.url, person: PERSON, host: HOST });
    const realOpen = fs.open;
    let lockReads = 0;
    const reads = spyOn(fs, "open").mockImplementation((async (
      ...args: Parameters<typeof fs.open>
    ) => {
      const handle = await realOpen(...args);
      if (String(args[0]) === lock) {
        const readHandle = handle.read.bind(handle);
        let begun = false;
        let fake: Buffer | undefined;
        handle.read = (async (...options: Parameters<typeof handle.read>) => {
          if (!begun) {
            begun = true;
            lockReads += 1;
            if (lockReads === 1) fake = Buffer.from("another process's value\n");
          }
          if (fake === undefined) return await readHandle(...options);
          const [buffer, offset] = options as unknown as [Buffer, number];
          const bytesRead = fake.copy(buffer, offset);
          fake = fake.subarray(bytesRead);
          return { bytesRead, buffer };
        }) as typeof handle.read;
      }
      return handle;
    }) as typeof fs.open);
    const renames = failRenames((_, to) => keptCopyFails && to.startsWith(`${path}.kept-`));
    let lost: KeptDeviceLogin | Error;
    try {
      lost = await finish(started, path);
    } finally {
      reads.mockRestore();
      renames.mockRestore();
    }
    expect(lost, `kept copy fails: ${keptCopyFails}`).toBeInstanceOf(Error);
    const message = (lost as Error).message;
    const cause = (lost as Error).cause;
    expect(message).toContain("cred-lost-1");
    expect(message).toContain(started.verificationUri);
    expect(message).not.toContain(dirname(path));
    const left = await leftBeside(path);
    expect(left.temporary, left.names.join(", ")).toEqual([]);
    expect(await stat(path).catch(() => null)).toBeNull();
    if (keptCopyFails) {
      expect(left.kept, left.names.join(", ")).toEqual([]);
      expect(message).not.toContain(".kept-");
      expect(cause).toBeInstanceOf(DeviceLoginLockLostError);
    } else {
      expect(left.kept, left.names.join(", ")).toHaveLength(1);
      const kept = left.kept[0] ?? "";
      expect((await readDeviceLogin(join(dirname(path), kept))).credentialId).toBe("cred-lost-1");
      expect(cause).toBeInstanceOf(KeptCopyError);
      expect((cause as KeptCopyError).suffix).toBe(kept.slice(basename(path).length));
      expect(message).toContain((cause as KeptCopyError).suffix);
      expect((cause as KeptCopyError).failure).toBeInstanceOf(DeviceLoginLockLostError);
    }
  }
});

test("a login kept whose lock is not let go is answered as kept, with no revoke", async () => {
  const stub = broker({ credentialId: "cred-kept-1" });
  const path = loginPath();
  const started = await startDeviceLogin({ brokerUrl: stub.url, person: PERSON, host: HOST });
  const renames = failRenames((from) => from === `${path}.lock`);
  let answer: KeptDeviceLogin | Error;
  try {
    answer = await finish(started, path);
  } finally {
    renames.mockRestore();
  }
  expect(answer).not.toBeInstanceOf(Error);
  const kept = answer as KeptDeviceLogin;
  expect(kept.credentialId).toBe("cred-kept-1");
  expect(kept.lockLeft).toContain("EIO");
  expect(kept.lockLeft).toContain("takes it over once it is 15 s old");
  expect(kept.lockLeft).not.toContain("revoke");
  expect((await readDeviceLogin(path)).credentialId).toBe("cred-kept-1");
});

test("a login whose save keeps its copy and whose lock is then not let go names the copy", async () => {
  const stub = broker({ credentialId: "cred-double-1" });
  const path = loginPath();
  const started = await startDeviceLogin({ brokerUrl: stub.url, person: PERSON, host: HOST });
  const renames = failRenames((from, to) => to === path || from === `${path}.lock`);
  let unsaved: KeptDeviceLogin | Error;
  try {
    unsaved = await finish(started, path);
  } finally {
    renames.mockRestore();
  }
  expect(unsaved).toBeInstanceOf(Error);
  const refusal = unsaved as Error;
  expect(refusal.message).toContain("cred-double-1");
  expect(refusal.message).toContain("needs no revoke");
  expect(refusal.message).toContain("delete it, since it holds the login's key and refresh token");
  expect(refusal.message).not.toContain("move the lock");
  expect(refusal.message).not.toContain(dirname(path));
  const left = await leftBeside(path);
  expect(left.kept, left.names.join(", ")).toHaveLength(1);
  expect(refusal.message).toContain((left.kept[0] ?? "").slice(basename(path).length));
  expect(left.names).toContain(`${basename(path)}.lock`);
  const kept = refusal.cause as Error;
  expect(kept.message).toContain(".kept-");
  expect((kept.cause as Error | undefined)?.message).toContain("move the lock beside");
  expect((kept.cause as Error | undefined)?.message).toContain("EIO");
});

function pathError(code: string, at: string): Error {
  return Object.assign(new Error(`${code}: ${at}`), { code });
}

// If this test fails because it is brittle, delete it.
test("an fs error of the lock's read or its release never prints the login's path", async () => {
  {
    const stub = broker({ credentialId: "cred-rm-1" });
    const path = loginPath();
    const started = await startDeviceLogin({ brokerUrl: stub.url, person: PERSON, host: HOST });
    const realRm = fs.rm;
    const rms = spyOn(fs, "rm").mockImplementation((async (...args: Parameters<typeof fs.rm>) => {
      const at = String(args[0]);
      if (at.startsWith(`${path}.lock.stale-`)) throw pathError("ERR_FS_EISDIR", at);
      return await realRm(...args);
    }) as typeof fs.rm);
    let answer: KeptDeviceLogin | Error;
    try {
      answer = await finish(started, path);
    } finally {
      rms.mockRestore();
    }
    expect(answer).not.toBeInstanceOf(Error);
    const kept = answer as KeptDeviceLogin;
    expect(kept.lockLeft).toContain("ERR_FS_EISDIR");
    expect(kept.lockLeft).not.toContain(dirname(path));
  }
  {
    const stub = broker({ credentialId: "cred-close-1" });
    const path = loginPath();
    const lock = `${path}.lock`;
    const started = await startDeviceLogin({ brokerUrl: stub.url, person: PERSON, host: HOST });
    const realOpen = fs.open;
    let closes = 0;
    const opens = spyOn(fs, "open").mockImplementation((async (
      ...args: Parameters<typeof fs.open>
    ) => {
      const handle = await realOpen(...args);
      if (String(args[0]) === lock && typeof args[1] === "number") {
        const close = handle.close.bind(handle);
        handle.close = async () => {
          await close();
          closes += 1;
          throw pathError("EIO", lock);
        };
      }
      return handle;
    }) as typeof fs.open);
    let answer: KeptDeviceLogin | Error;
    try {
      answer = await finish(started, path);
    } finally {
      opens.mockRestore();
    }
    expect(closes).toBeGreaterThan(0);
    expect(answer).toBeInstanceOf(Error);
    const message = (answer as Error).message;
    expect(message).toContain("EIO");
    expect(message).toContain("needs no revoke");
    expect(message).not.toContain(dirname(path));
  }
});

test("a removal of what a save leaves that fails stops no save, and prints no path", async () => {
  const stub = broker({ credentialId: "cred-swept-1" });
  const path = loginPath();
  await mkdir(dirname(path), { recursive: true, mode: 0o700 });
  const left = join(dirname(path), `.device-login-${randomUUID()}.json.tmp`);
  await fs.writeFile(left, "{}", { mode: 0o600 });
  const old = new Date(Date.now() - DEVICE_LOGIN_STALE_LOCK_MS - 1_000);
  await fs.utimes(left, old, old);
  const started = await startDeviceLogin({ brokerUrl: stub.url, person: PERSON, host: HOST });
  const realRm = fs.rm;
  let failed = 0;
  const rms = spyOn(fs, "rm").mockImplementation((async (...args: Parameters<typeof fs.rm>) => {
    const at = String(args[0]);
    if (/^\.device-login-[0-9a-f-]{36}\.json\.tmp$/.test(basename(at))) {
      failed += 1;
      throw pathError("EACCES", at);
    }
    return await realRm(...args);
  }) as typeof fs.rm);
  let answer: KeptDeviceLogin | Error;
  try {
    answer = await finish(started, path);
  } finally {
    rms.mockRestore();
  }
  expect(failed).toBe(2);
  expect(answer).not.toBeInstanceOf(Error);
  expect((answer as KeptDeviceLogin).credentialId).toBe("cred-swept-1");
  expect((await readDeviceLogin(path)).credentialId).toBe("cred-swept-1");
  expect(await readdir(dirname(path))).toContain(basename(left));
});
