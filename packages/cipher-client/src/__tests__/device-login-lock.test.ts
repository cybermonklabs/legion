import { expect, jest, spyOn, test } from "bun:test";
import { closeSync, constants, ftruncateSync, futimesSync, mkdirSync, openSync } from "node:fs";
import * as fs from "node:fs/promises";
import { chmod, readdir, readFile, stat, utimes, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { writeDeviceLoginFile } from "../../test/device-logins";
import { withDeviceLoginLock } from "../device-login";
import { readDeviceLogin } from "../device-login-file";
import { DEVICE_LOGIN_STALE_LOCK_MS, loginLockHeldBy } from "../device-login-lock";
import { LockHeldError } from "../token-errors";

const makeDirectory = temporaryDirectories("device-login-lock");

function loginPath(): string {
  return join(makeDirectory(), "legion", "device-login.json");
}

function staleTime(): Date {
  return new Date(Date.now() - DEVICE_LOGIN_STALE_LOCK_MS - 1_000);
}

function holdTheRead(match: (path: string, read: string) => boolean, go: Promise<void>) {
  const reached = Promise.withResolvers<string>();
  let armed = false;
  let held = false;
  const hold = async (path: string, read: unknown) => {
    if (armed && !held && typeof read === "string" && match(path, read)) {
      held = true;
      reached.resolve(read);
      await go;
    }
  };
  const realRead = fs.readFile;
  const reads = spyOn(fs, "readFile").mockImplementation((async (
    ...args: Parameters<typeof fs.readFile>
  ) => {
    const read = await realRead(...args);
    await hold(String(args[0]), read);
    return read;
  }) as typeof fs.readFile);
  const realOpen = fs.open;
  const opens = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    const handle = await realOpen(...args);
    const readHandle = handle.readFile.bind(handle);
    handle.readFile = (async (...options: Parameters<typeof handle.readFile>) => {
      const read = await readHandle(...options);
      await hold(String(args[0]), read);
      return read;
    }) as typeof handle.readFile;
    return handle;
  }) as typeof fs.open);
  return {
    read: reached.promise,
    arm: () => {
      armed = true;
    },
    restore: () => {
      reads.mockRestore();
      opens.mockRestore();
    },
  };
}

test("a live holder refreshes its actual lock on the five-second beat", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  jest.useFakeTimers();
  const start = Date.now();
  try {
    await withDeviceLoginLock(path, async () => {
      const old = new Date(start - 12_000);
      await utimes(lock, old, old);
      const touched = Promise.withResolvers<void>();
      const realUtimes = fs.utimes;
      const touches = spyOn(fs, "utimes").mockImplementation((...args) => {
        const write = realUtimes(...args);
        if (args[0] === lock) void write.then(touched.resolve, touched.reject);
        return write;
      });
      try {
        jest.advanceTimersByTime(4_999);
        expect(touches).not.toHaveBeenCalled();
        expect((await stat(lock)).mtimeMs).toBeCloseTo(old.getTime(), 2);
        jest.advanceTimersByTime(1);
        expect(touches).toHaveBeenCalledTimes(1);
        await touched.promise;
        expect((await stat(lock)).mtimeMs).toBeCloseTo(start + 5_000, 2);
      } finally {
        touches.mockRestore();
      }
    });
  } finally {
    jest.useRealTimers();
  }
});

test("the login's lock waits for a live holder and takes a stale one", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;

  await writeFile(lock, "another process");
  let waits = 0;
  let ranAfter = -1;
  await withDeviceLoginLock(
    path,
    async () => {
      ranAfter = waits;
    },
    {
      sleep: async () => {
        waits += 1;
        if (waits === 3) await Bun.file(lock).delete();
      },
    }
  );
  expect(ranAfter).toBe(3);
  expect(await stat(lock).catch(() => null)).toBeNull();

  await writeFile(lock, "a process that died holding it");
  const old = staleTime();
  await utimes(lock, old, old);
  let staleWaits = 0;
  await withDeviceLoginLock(path, async () => {}, {
    sleep: async () => {
      staleWaits += 1;
    },
  });
  expect(staleWaits).toBe(0);

  await writeFile(lock, "another process");
  const caller = new AbortController();
  let ran = false;
  const stopped = await withDeviceLoginLock(
    path,
    async () => {
      ran = true;
    },
    {
      signal: caller.signal,
      sleep: async () => {
        caller.abort(new Error("the caller's deadline"));
      },
    }
  ).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(stopped).toBeInstanceOf(LockHeldError);
  expect(stopped?.message).toContain("lock beside");
  expect((stopped?.cause as Error | undefined)?.message).toBe("the caller's deadline");
  expect(ran).toBe(false);
  expect(await readFile(lock, "utf8")).toBe("another process");
  await Bun.file(lock).delete();
});

test("a replaced holder stops refreshing the lock after its work settles", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  const nextHolder = "another process that took the lock over";
  const replacementTime = new Date(Date.now() - 3_000);
  jest.useFakeTimers();
  try {
    await withDeviceLoginLock(path, async (held) => {
      expect(await held()).toBe(true);
      await writeFile(lock, nextHolder);
      await utimes(lock, replacementTime, replacementTime);
      expect(await held()).toBe(false);
    });
    expect(jest.getTimerCount()).toBe(0);
    jest.advanceTimersByTime(5_000);
    expect(await readFile(lock, "utf8")).toBe(nextHolder);
    expect((await stat(lock)).mtimeMs).toBeCloseTo(replacementTime.getTime(), 2);
  } finally {
    jest.useRealTimers();
  }
});

test("a take-over waits while another caller takes over, and not for one that died doing so", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  const steal = `${lock}.steal`;
  const old = staleTime();
  await writeFile(lock, "a process that died holding it");
  await utimes(lock, old, old);

  await writeFile(steal, "another caller taking over");
  let waits = 0;
  let ranAfter = -1;
  await withDeviceLoginLock(
    path,
    async () => {
      ranAfter = waits;
    },
    {
      sleep: async () => {
        waits += 1;
        if (waits === 3) await Bun.file(steal).delete();
      },
    }
  );
  expect(ranAfter).toBe(3);

  await writeFile(lock, "a process that died holding it");
  await utimes(lock, old, old);
  await writeFile(steal, "a caller that died taking over");
  const stealOld = new Date(Date.now() - 6_000);
  await utimes(steal, stealOld, stealOld);
  let deadWaits = 0;
  await withDeviceLoginLock(path, async () => {}, {
    sleep: async () => {
      deadWaits += 1;
    },
  });
  expect(deadWaits).toBe(1);
  expect(await stat(steal).catch(() => null)).toBeNull();
});

test("of two callers inside one take-over, the one that comes second puts the lock back", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  await writeFile(lock, "a process that died holding it");
  const old = staleTime();
  await utimes(lock, old, old);

  const aTaking = Promise.withResolvers<void>();
  const aGoes = Promise.withResolvers<void>();
  let bHolds = false;
  let heldAtFirstWait = "";
  let ranWhileBHeld: boolean | undefined;
  const a = withDeviceLoginLock(
    path,
    async () => {
      ranWhileBHeld = bHolds;
    },
    {
      at: async (step) => {
        if (step !== "taking") return;
        aTaking.resolve();
        await aGoes.promise;
      },
      sleep: async () => {
        if (heldAtFirstWait === "") {
          heldAtFirstWait = await readFile(lock, "utf8").catch(() => "(no lock)");
        }
        bHolds = false;
        await Bun.file(lock).delete();
      },
    }
  );
  await aTaking.promise;
  await writeFile(lock, "B holds it");
  bHolds = true;
  aGoes.resolve();
  await a;
  expect(heldAtFirstWait).toBe("B holds it");
  expect(ranWhileBHeld).toBe(false);
  expect(await stat(lock).catch(() => null)).toBeNull();
});

test("a dead take-over lock is removed only while it is still the dead one", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  const steal = `${lock}.steal`;
  const old = staleTime();
  await writeFile(lock, "a process that died holding it");
  await utimes(lock, old, old);
  await writeFile(steal, "a caller that died taking over");
  const stealOld = new Date(Date.now() - 6_000);
  await utimes(steal, stealOld, stealOld);

  const bFound = Promise.withResolvers<void>();
  const bGoes = Promise.withResolvers<void>();
  let stealAtFirstWait = "";
  const b = withDeviceLoginLock(path, async () => {}, {
    at: async (step) => {
      if (step !== "steal-stale" || stealAtFirstWait !== "") return;
      bFound.resolve();
      await bGoes.promise;
    },
    sleep: async () => {
      if (stealAtFirstWait === "") {
        stealAtFirstWait = await readFile(steal, "utf8").catch(() => "(no take-over lock)");
      }
      await Bun.file(steal).delete();
    },
  });
  await bFound.promise;
  await writeFile(steal, "C takes over");
  bGoes.resolve();
  await b;
  expect(stealAtFirstWait).toBe("C takes over");
  expect(await stat(steal).catch(() => null)).toBeNull();
});

test("a named pipe at the lock's path is taken over as a dead lock, and read without waiting", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  expect(Bun.spawnSync(["mkfifo", lock]).exitCode).toBe(0);
  const old = staleTime();
  await utimes(lock, old, old);
  let heldAtFirst: boolean | undefined;
  let heldAfterSwap: boolean | undefined;
  await withDeviceLoginLock(path, async (held) => {
    heldAtFirst = await held();
    await Bun.file(lock).delete();
    expect(Bun.spawnSync(["mkfifo", lock]).exitCode).toBe(0);
    heldAfterSwap = await held();
  });
  expect(heldAtFirst).toBe(true);
  expect(heldAfterSwap).toBe(false);
  expect((await readdir(dirname(path))).sort()).toEqual([
    "device-login.json",
    "device-login.json.lock",
  ]);
}, 10_000);

test("whether a process holds the lock is read as every caller reads it: no lock, its own, another's, a named pipe, a link", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  expect(loginLockHeldBy(path, process.pid)).toBe(false);
  await writeFile(lock, `${process.pid} ${crypto.randomUUID()}\n`);
  expect(loginLockHeldBy(path, process.pid)).toBe(true);
  expect(loginLockHeldBy(path, process.pid + 1)).toBe(false);
  await Bun.file(lock).delete();
  expect(Bun.spawnSync(["mkfifo", lock]).exitCode).toBe(0);
  expect(loginLockHeldBy(path, process.pid)).toBe(false);
  await Bun.file(lock).delete();
  const elsewhere = join(dirname(path), "elsewhere.lock");
  await writeFile(elsewhere, `${process.pid} ${crypto.randomUUID()}\n`);
  await fs.symlink(elsewhere, lock);
  expect(loginLockHeldBy(path, process.pid)).toBe(false);
});

test("this process holds the lock from before its pid is in the lock file, so an exit decided on the read never leaves it empty", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  let created: { value: string; held: boolean } | undefined;
  const realOpen = fs.open;
  const opens = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    const handle = await realOpen(...args);
    if (String(args[0]) === lock && args[1] === "wx") {
      created = {
        value: await fs.readFile(lock, "utf8"),
        held: loginLockHeldBy(path, process.pid),
      };
    }
    return handle;
  }) as typeof fs.open);
  try {
    await withDeviceLoginLock(path, async () => {});
  } finally {
    opens.mockRestore();
  }
  expect(created).toEqual({ value: "", held: true });
  expect(loginLockHeldBy(path, process.pid)).toBe(false);
});

test("a take-over that finds the holder back just before it moves the lock puts the lock back", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  await writeFile(lock, "a process that stopped holding it");
  const old = staleTime();
  await utimes(lock, old, old);

  const aTaking = Promise.withResolvers<void>();
  const aGoes = Promise.withResolvers<void>();
  let takingOnce = false;
  let lockAtFirstWait = "";
  let ran = false;
  const a = withDeviceLoginLock(
    path,
    async () => {
      ran = true;
    },
    {
      at: async (step) => {
        if (step !== "taking" || takingOnce) return;
        takingOnce = true;
        aTaking.resolve();
        await aGoes.promise;
      },
      sleep: async () => {
        if (lockAtFirstWait === "") {
          lockAtFirstWait = await readFile(lock, "utf8").catch(() => "(no lock)");
        }
        await Bun.file(lock).delete();
      },
    }
  );
  await Promise.race([aTaking.promise, a]);
  const now = new Date();
  await utimes(lock, now, now).catch(() => {});
  aGoes.resolve();
  await a;
  expect(lockAtFirstWait).toBe("a process that stopped holding it");
  expect(ran).toBe(true);
  expect(await readdir(dirname(path))).toEqual(["device-login.json"]);
});

test("a holder that lets go leaves the lock another caller took from it while it was stopped", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  let aValue = "";
  const aGoes = Promise.withResolvers<void>();
  const look = holdTheRead((_, read) => read === aValue, aGoes.promise);
  const bWorking = Promise.withResolvers<() => Promise<boolean>>();
  const bEnds = Promise.withResolvers<void>();
  let b: Promise<void> | undefined;
  try {
    const a = withDeviceLoginLock(path, async () => {
      aValue = await readFile(lock, "utf8");
      look.arm();
    });
    await look.read;
    const old = staleTime();
    await utimes(lock, old, old);
    b = withDeviceLoginLock(path, async (held) => {
      bWorking.resolve(held);
      await bEnds.promise;
    });
    const bHeld = await bWorking.promise;
    const bValue = await readFile(lock, "utf8");
    expect(bValue).not.toBe(aValue);
    expect(await bHeld()).toBe(true);
    aGoes.resolve();
    await a;
    expect(await readFile(lock, "utf8").catch(() => "(no lock)")).toBe(bValue);
    expect(await bHeld()).toBe(true);
  } finally {
    aGoes.resolve();
    bEnds.resolve();
    await b;
    look.restore();
  }
  expect(await readdir(dirname(path))).toEqual(["device-login.json"]);
});

test("a caller that lets go of its take-over lock leaves the one another caller took from it", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  const steal = `${lock}.steal`;
  const old = staleTime();
  await writeFile(lock, "a process that stopped holding it");
  await utimes(lock, old, old);

  const aFound = Promise.withResolvers<void>();
  const aGoesOn = Promise.withResolvers<void>();
  const aLetsGo = Promise.withResolvers<void>();
  const aWaits = Promise.withResolvers<void>();
  const dDone = Promise.withResolvers<void>();
  const dTaking = Promise.withResolvers<void>();
  const dGoes = Promise.withResolvers<void>();
  const look = holdTheRead((file) => file.startsWith(steal), aLetsGo.promise);
  let aFoundOnce = false;
  let d: Promise<void> | undefined;
  let a: Promise<void> | undefined;
  try {
    a = withDeviceLoginLock(path, async () => {}, {
      at: async (step) => {
        if (step !== "lock-stale" || aFoundOnce) return;
        aFoundOnce = true;
        aFound.resolve();
        await aGoesOn.promise;
      },
      sleep: async () => {
        aWaits.resolve();
        await dDone.promise;
      },
    });
    await aFound.promise;
    const now = new Date();
    await utimes(lock, now, now);
    look.arm();
    aGoesOn.resolve();
    const aSteal = await look.read;

    const stealOld = new Date(Date.now() - 6_000);
    await utimes(steal, stealOld, stealOld);
    await utimes(lock, old, old);
    let dTakingOnce = false;
    d = withDeviceLoginLock(path, async () => {}, {
      at: async (step) => {
        if (step !== "taking" || dTakingOnce) return;
        dTakingOnce = true;
        dTaking.resolve();
        await dGoes.promise;
      },
      sleep: async () => {},
    });
    await Promise.race([dTaking.promise, d]);
    const dSteal = await readFile(steal, "utf8").catch(() => "(no take-over lock)");
    expect(dSteal).not.toBe(aSteal);
    expect(dSteal).not.toBe("(no take-over lock)");

    aLetsGo.resolve();
    await aWaits.promise;
    expect(await readFile(steal, "utf8").catch(() => "(no take-over lock)")).toBe(dSteal);

    dGoes.resolve();
    await d;
  } finally {
    aGoesOn.resolve();
    aLetsGo.resolve();
    dGoes.resolve();
    dDone.resolve();
    await d;
    await a;
    look.restore();
  }
  expect(await readdir(dirname(path))).toEqual(["device-login.json"]);
});

test("a holder whose work fails and whose release then fails is told the work's failure", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  const realRename = fs.rename;
  const renames = spyOn(fs, "rename").mockImplementation((async (
    from: Parameters<typeof fs.rename>[0],
    to: Parameters<typeof fs.rename>[1]
  ) => {
    if (String(from) === lock) throw Object.assign(new Error("refused"), { code: "EIO" });
    return await realRename(from, to);
  }) as typeof fs.rename);
  const failure = new Error("the work's own failure");
  let caught: unknown;
  try {
    caught = await withDeviceLoginLock(path, async () => {
      throw failure;
    }).catch((error: unknown) => error);
  } finally {
    renames.mockRestore();
  }
  expect(caught).toBe(failure);
  expect((failure.cause as Error | undefined)?.message).toContain("move the lock beside");
  expect((failure.cause as Error | undefined)?.message).toContain("EIO");
  expect(await readdir(dirname(path))).toContain("device-login.json.lock");
});

function failTheRelease(lock: string) {
  const realRename = fs.rename;
  return spyOn(fs, "rename").mockImplementation((async (
    from: Parameters<typeof fs.rename>[0],
    to: Parameters<typeof fs.rename>[1]
  ) => {
    if (String(from) === lock) throw Object.assign(new Error("refused"), { code: "EIO" });
    return await realRename(from, to);
  }) as typeof fs.rename);
}

test("a holder whose work fails with a cause of its own, and whose release then fails, keeps both", async () => {
  class WorkFailure extends Error {}
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  const why = new Error("the work's own cause");
  const failure = new WorkFailure("the work's own failure", { cause: why });
  const renames = failTheRelease(lock);
  let caught: unknown;
  try {
    caught = await withDeviceLoginLock(path, async () => {
      throw failure;
    }).catch((error: unknown) => error);
  } finally {
    renames.mockRestore();
  }
  expect(caught).toBe(failure);
  expect(caught).toBeInstanceOf(WorkFailure);
  expect(failure.cause).toBe(why);
  const released = "releaseFailure" in failure ? failure.releaseFailure : undefined;
  expect(released).toBeInstanceOf(Error);
  const said = released instanceof Error ? released.message : "";
  expect(said).toContain("move the lock beside");
  expect(said).toContain("EIO");
  expect(await readdir(dirname(path))).toContain("device-login.json.lock");
});

test("a holder whose work fails with an error that takes no field is told that very error", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  const failure = Object.freeze(new Error("the work's own failure"));
  const renames = failTheRelease(lock);
  let caught: unknown;
  try {
    caught = await withDeviceLoginLock(path, async () => {
      throw failure;
    }).catch((error: unknown) => error);
  } finally {
    renames.mockRestore();
  }
  expect(caught).toBe(failure);
  expect(await readdir(dirname(path))).toContain("device-login.json.lock");
});

test("a lock in a directory others may write is refused before it is opened or made", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  await chmod(dirname(path), 0o777);
  let ran = false;
  const refused = await withDeviceLoginLock(path, async () => {
    ran = true;
  }).then(
    () => null,
    (error: unknown) => error as Error
  );
  expect(refused?.message).toContain("mode 0777");
  expect(refused?.message).toContain("chmod 700");
  expect(ran).toBe(false);
  expect(await readdir(dirname(path))).toEqual(["device-login.json"]);
});

test("a link at the lock's path is no holder's lock, even to a file holding the holder's value", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  const copy = join(dirname(path), "a-copy-of-the-lock");
  let heldThroughLink: boolean | undefined;
  await withDeviceLoginLock(path, async (held) => {
    await writeFile(copy, await readFile(lock, "utf8"));
    await fs.rm(lock);
    await fs.symlink(copy, lock);
    heldThroughLink = await held();
  });
  expect(heldThroughLink).toBe(false);
  expect((await fs.lstat(lock)).isSymbolicLink()).toBe(true);
});

test("the login and its lock are opened to be read as no terminal, and the lock not through a link", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  const opened: { path: string; flags: number }[] = [];
  const realOpen = fs.open;
  const opens = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    if (typeof args[1] === "number") opened.push({ path: String(args[0]), flags: args[1] });
    return await realOpen(...args);
  }) as typeof fs.open);
  try {
    await withDeviceLoginLock(path, async (held) => {
      expect(await held()).toBe(true);
      await readDeviceLogin(path);
    });
  } finally {
    opens.mockRestore();
  }
  const ofLogin = opened.filter((open) => open.path === path);
  const ofLock = opened.filter((open) => open.path === lock);
  expect(ofLogin.length).toBeGreaterThan(0);
  expect(ofLock.length).toBeGreaterThan(0);
  for (const open of ofLogin) expect(open.flags & constants.O_NOCTTY).toBe(constants.O_NOCTTY);
  const lockFlags = constants.O_NOCTTY | constants.O_NOFOLLOW;
  for (const open of ofLock) expect(open.flags & lockFlags).toBe(lockFlags);
});

// If this test fails because it is brittle, delete it.
test("a look at the lock takes its status from its one open of it, not from its path again", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  let looking = false;
  const opened: string[] = [];
  const lookups: string[] = [];
  const realOpen = fs.open;
  const opens = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    if (looking && String(args[0]) === lock) opened.push(String(args[0]));
    return await realOpen(...args);
  }) as typeof fs.open);
  const realStat = fs.stat;
  const stats = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof fs.stat>
  ) => {
    if (looking && String(args[0]) === lock) lookups.push(`stat ${String(args[0])}`);
    return await realStat(...args);
  }) as typeof fs.stat);
  const realLstat = fs.lstat;
  const lstats = spyOn(fs, "lstat").mockImplementation((async (
    ...args: Parameters<typeof fs.lstat>
  ) => {
    if (looking && String(args[0]) === lock) lookups.push(`lstat ${String(args[0])}`);
    return await realLstat(...args);
  }) as typeof fs.lstat);
  let stillHeld: boolean | undefined;
  try {
    await withDeviceLoginLock(path, async (held) => {
      looking = true;
      stillHeld = await held();
      looking = false;
    });
  } finally {
    opens.mockRestore();
    stats.mockRestore();
    lstats.mockRestore();
  }
  expect(stillHeld).toBe(true);
  expect(opened).toEqual([lock]);
  expect(lookups).toEqual([]);
});

test("a link to nothing at the lock's path is waited for while fresh, and taken over once stale", async () => {
  const path = loginPath();
  await writeDeviceLoginFile(path, "http://127.0.0.1:1");
  const lock = `${path}.lock`;
  let caller = new AbortController();
  let makes = 0;
  const realOpen = fs.open;
  const opens = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    if (String(args[0]) === lock && args[1] === "wx") {
      makes += 1;
      if (makes > 50) caller.abort(new Error("the caller spun"));
    }
    return await realOpen(...args);
  }) as typeof fs.open);
  try {
    await fs.symlink(join(dirname(path), "nothing"), lock);
    let waits = 0;
    await withDeviceLoginLock(path, async () => {}, {
      signal: caller.signal,
      sleep: async () => {
        waits += 1;
        await fs.rm(lock, { force: true });
      },
    });
    expect(waits).toBe(1);
    caller = new AbortController();
    makes = 0;
    await fs.symlink(join(dirname(path), "nothing"), lock);
    const old = staleTime();
    await fs.lutimes(lock, old, old);
    let staleWaits = 0;
    await withDeviceLoginLock(path, async () => {}, {
      signal: caller.signal,
      sleep: async () => {
        staleWaits += 1;
      },
    });
    expect(staleWaits).toBe(0);
  } finally {
    opens.mockRestore();
  }
  expect(await readdir(dirname(path))).toEqual(["device-login.json"]);
});

test("a lock over 64 KiB is taken over as stale without being read whole", async () => {
  const path = loginPath();
  mkdirSync(dirname(path), { mode: 0o700 });
  const lock = `${path}.lock`;
  const fd = openSync(lock, "wx", 0o600);
  try {
    ftruncateSync(fd, 64 * 1024 + 1);
    const old = staleTime();
    futimesSync(fd, old, old);
  } finally {
    closeSync(fd);
  }
  let longest = 0;
  const realOpen = fs.open;
  const opens = spyOn(fs, "open").mockImplementation((async (
    ...args: Parameters<typeof fs.open>
  ) => {
    const handle = await realOpen(...args);
    if (String(args[0]).startsWith(lock)) {
      const readHandle = handle.readFile.bind(handle);
      handle.readFile = (async (...options: Parameters<typeof handle.readFile>) => {
        const read = await readHandle(...options);
        longest = Math.max(longest, read.length);
        return read;
      }) as typeof handle.readFile;
    }
    return handle;
  }) as typeof fs.open);
  try {
    await withDeviceLoginLock(path, async () => {}, {
      sleep: async () => {
        throw new Error("the stale lock was not taken over");
      },
    });
  } finally {
    opens.mockRestore();
  }
  expect(longest).toBeGreaterThan(0);
  expect(longest).toBeLessThanOrEqual(64 * 1024);
  expect(await readdir(dirname(path))).toEqual([]);
});

const WAITER = `
(async () => {
  const { withDeviceLoginLock } = await import(process.env.LOGIN_LOCK_MODULE);
  const { TRADE_ATTEMPT_MS } = await import(process.env.TRADE_ATTEMPT_MODULE);
  try {
    await withDeviceLoginLock(process.env.LOGIN_PATH, async () => process.stdout.write("took the lock\\n"), {
      signal: AbortSignal.timeout(TRADE_ATTEMPT_MS),
    });
  } catch (error) {
    process.stdout.write(error.name + "\\n");
  }
})();
`;

test("a waiter with a short trade budget leaves a heartbeating holder's lock alone", async () => {
  const path = loginPath();
  const release = Promise.withResolvers<void>();
  const holding = Promise.withResolvers<void>();
  let stillHeld = false;
  const holder = withDeviceLoginLock(path, async (held) => {
    holding.resolve();
    await release.promise;
    stillHeld = await held();
  });
  await holding.promise;
  const waiter = Bun.spawn([process.execPath, "-e", WAITER], {
    env: {
      ...process.env,
      AGENT_SECRETS_TRADE_ATTEMPT_MS: "2000",
      LOGIN_PATH: path,
      LOGIN_LOCK_MODULE: join(import.meta.dir, "..", "device-login.ts"),
      TRADE_ATTEMPT_MODULE: join(import.meta.dir, "..", "token-client.ts"),
    },
    stdout: "pipe",
    stderr: "inherit",
  });
  let watchdogFired = false;
  const watchdog = setTimeout(() => {
    watchdogFired = true;
    waiter.kill();
  }, 10_000);
  let said = "";
  try {
    said = await new Response(waiter.stdout).text();
    await waiter.exited;
  } finally {
    clearTimeout(watchdog);
    release.resolve();
    await holder;
  }
  expect(watchdogFired).toBe(false);
  expect(said.trim()).toBe("LockHeldError");
  expect(stillHeld).toBe(true);
}, 20_000);
