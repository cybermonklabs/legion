import { describe, expect, test } from "bun:test";
import type { RoleMailCopy } from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import type { HeartbeatAnswer } from "../native/heartbeat";
import type { MailHost, RoleGiven } from "../native/host";
import { NativeMail } from "../native/native-mail";
import type { RoleAnswer, RoleRequest } from "../native/role";

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const REVIEWER = { role: "reviewer", project: "ACME" };
const TESTER = { role: "tester", project: "ACME" };
const PLANNER = { role: "planner", project: "ACME" };
const HELD = { result: "held", holder_epoch: 7n } as const;
const DONE = { result: "done" } as const;
const ME = {
  session: "s1",
  client_instance_id: "p1",
  holder_state: "live",
  last_seen: null,
  handed_back: false,
} as const;

interface Sent {
  readonly request: RoleRequest;
  readonly answer: (answer: RoleAnswer) => void;
  dropped: boolean;
}

interface Beat {
  readonly end: boolean;
  readonly at: number;
  readonly answer: (answer: HeartbeatAnswer) => void;
  dropped: boolean;
}

class Rig {
  readonly clock: Timeline;
  readonly sent: Sent[] = [];
  readonly seen: string[] = [];
  readonly logged: string[] = [];
  readonly given: RoleGiven[] = [];
  readonly beats: Beat[] = [];
  onGive: MailHost["give"] = () => {};
  onTell: (role: string, kind: string) => void = () => {};
  onSend: (request: RoleRequest) => void = () => {};
  onBeat: () => void = () => {};
  onDrop: (verb: RoleRequest["verb"]) => void = () => {};
  onLog: () => void = () => {};
  random = () => 0;
  readonly mail: NativeMail;

  constructor(settleTurns = 1) {
    this.clock = new Timeline(1_800_000_000_000, settleTurns);
    const host: MailHost = {
      give: (given) => {
        const name = given.kind === "copy" ? given.mail.copy : given.kind;
        this.seen.push(`give ${name}`);
        this.given.push(given);
        return this.onGive(given);
      },
      tell: (role, notice) => {
        this.seen.push(`${role.role} ${notice.kind}`);
        this.onTell(role.role, notice.kind);
      },
      tellSession: (notice) => {
        this.seen.push(notice.kind);
        this.onTell("session", notice.kind);
      },
    };
    this.mail = new NativeMail({
      session: "s1",
      process: "p1",
      host,
      capabilities: () => [],
      log: (level, text) => {
        this.logged.push(`${level}: ${text}`);
        this.onLog();
      },
      clock: this.clock,
      random: () => this.random(),
      wire: {
        send: (request, answer) => {
          this.onSend(request);
          const sent = { request, answer, dropped: false };
          this.sent.push(sent);
          this.seen.push(`${request.verb} ${request.request.role}`);
          return () => {
            sent.dropped = true;
            this.onDrop(request.verb);
          };
        },
        close: () => {},
        beat: (end, answer) => {
          this.onBeat();
          const beat = {
            end,
            at: this.clock.now(),
            answer: (said: HeartbeatAnswer) => !beat.dropped && answer(said),
            dropped: false,
          };
          this.beats.push(beat);
          this.seen.push(end ? "end" : "beat");
          return () => {
            beat.dropped = true;
          };
        },
      },
    });
  }

  answer(verb: RoleRequest["verb"], answer: RoleAnswer, role?: string): this {
    this.sent
      .filter(
        ({ request }) =>
          request.verb === verb && (role ?? request.request.role) === request.request.role
      )
      .at(-1)
      ?.answer(answer);
    return this;
  }

  holds(...copies: readonly number[]): this {
    this.mail.want(REVIEWER);
    this.mail.up();
    this.beats.at(-1)?.answer({ result: "stands" });
    this.answer("claim", HELD).answer("catchup", page(copies));
    this.since();
    return this;
  }

  async wait(ms: number): Promise<this> {
    await this.clock.runUntil(this.clock.now() + ms);
    return this;
  }

  since(): string[] {
    return this.seen.splice(0);
  }
}

function copy(seq: number): RoleMailCopy {
  return {
    copy: `m${seq}`,
    seq: BigInt(seq),
    first_at: 1,
    repeat: false,
    publication_digest: "d",
    origin_subject: "o",
    origin_project: "ACME",
    body: envelopeText(`m${seq}`),
  };
}

function page(seqs: readonly number[]) {
  return {
    result: "page" as const,
    next: BigInt(seqs.at(-1) ?? 0),
    more: false,
    gap_at: null,
    copies: seqs.map(copy),
  };
}

describe("the roles of a session", () => {
  test("K1: the heartbeat goes before the claims, and each role stands alone", () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.want(TESTER, "s0");
    rig.mail.up();
    expect(rig.since()).toEqual(["beat", "claim reviewer", "claim tester"]);
    expect(rig.sent.map(({ request }) => request.request)).toEqual([
      { ...REVIEWER, client_instance_id: "p1", mode: "soft" },
      { ...TESTER, client_instance_id: "p1", mode: "soft", previous_session_id: "s0" },
    ]);
    rig.sent[1]?.answer(HELD);
    expect(rig.since()).toEqual(["tester held", "catchup tester"]);
  });

  test("P1: a push reads the mail of the project whose epoch it names", () => {
    const rig = new Rig().holds();
    const elsewhere = { role: "reviewer", project: "OPS" };
    rig.mail.want(elsewhere);
    rig.answer("claim", { ...HELD, holder_epoch: 8n }).answer("catchup", page([]));
    rig.since();
    rig.mail.push("reviewer", 8n);
    expect(rig.sent.at(-1)?.request.request).toEqual({ ...elsewhere, holder_epoch: 8n, after: 0n });
    expect(rig.since()).toEqual(["catchup reviewer"]);
  });

  test("two roles with one epoch are told apart by their names", () => {
    const rig = new Rig().holds();
    rig.mail.want(TESTER);
    rig.answer("claim", HELD).answer("catchup", page([]));
    rig.since();
    rig.mail.push("tester", 7n);
    expect(rig.since()).toEqual(["catchup tester"]);
  });

  test("rule 11: each regular heartbeat brings a read of the holder", async () => {
    const rig = await new Rig().holds().wait(90 * SECOND);
    expect(rig.since()).toEqual(["beat", "read reviewer"]);
  });

  test("a request ends its wait once its answer counts no more", async () => {
    const rig = new Rig().holds();
    expect(rig.sent.map(({ dropped }) => dropped)).toEqual([true, true]);
    rig.mail.push("reviewer", 7n);
    await rig.wait(5 * SECOND);
    expect(rig.sent.slice(2).map(({ dropped }) => dropped)).toEqual([true, false]);
  });
});

describe("a host", () => {
  test("that answers inside give is heard before the next item starts", () => {
    const rig = new Rig();
    rig.onGive = ({ answer }) => answer("not-now");
    rig.holds(1, 2);
    expect(rig.given.map((given) => given.kind === "copy" && given.mail.copy)).toEqual(["m1"]);
  });

  test("R19: that puts off two from inside a call gets nothing later before they come again", async () => {
    for (const words of [
      ["handled", "not-now", "not-now"],
      ["not-now", "handled", "not-now"],
      ["not-now", "not-now", "handled"],
    ] as const) {
      const rig = new Rig();
      rig.onGive = () => {
        if (rig.given.length !== 3) return;
        for (const [at, word] of words.entries()) rig.given[at]?.answer(word);
      };
      rig.holds(1, 2, 3, 4);
      const putOff = ["m1", "m2", "m3"].filter((_, at) => words[at] === "not-now");
      await rig.wait(4_999);
      expect(rig.since().filter((what) => what.startsWith("give"))).toEqual([]);
      await rig.wait(1);
      const gives = rig.since().filter((what) => what.startsWith("give"));
      expect(gives.slice(0, 2)).toEqual(putOff.map((name) => `give ${name}`));
    }
  });

  test("that answers several calls inside one give is heard whole before the next item starts", () => {
    const rig = new Rig();
    rig.onGive = ({ answer }) => {
      if (rig.given.length === 17) for (const at of [0, 1]) rig.given[at]?.answer("handled");
      if (rig.given.length === 18) answer("not-now");
    };
    rig.holds(...Array.from({ length: 20 }, (_, i) => i + 1));
    expect(rig.given).toHaveLength(16);
    rig.given[2]?.answer("handled");
    expect(rig.given).toHaveLength(18);
  });

  test("whose give throws has not got the item, and gets it again", async () => {
    const rig = new Rig();
    rig.onGive = () => {
      throw new Error("the queue is closed");
    };
    rig.holds(1, 2);
    rig.onGive = () => {};
    expect(rig.logged).toEqual([
      "error: role reviewer of ACME: give failed: Error: the queue is closed",
    ]);
    await rig.wait(5 * SECOND);
    expect(rig.since()).toEqual(["give m1", "give m2"]);
  });

  test("whose give fails with an error of no text has not got the item, and gets it again", async () => {
    const rig = new Rig();
    rig.onGive = () => {
      throw Object.create(null);
    };
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.answer("claim", HELD);
    expect(() => rig.answer("catchup", page([1]))).not.toThrow();
    rig.onGive = () => {};
    rig.since();
    await rig.wait(5 * SECOND);
    expect(rig.since()).toContain("give m1");
  });

  test("whose rights end beside a connection that stands gets nothing more, and no role is claimed", async () => {
    const rig = new Rig().holds(...Array.from({ length: 17 }, (_, i) => i + 1));
    rig.mail.noRights();
    rig.given[0]?.answer("handled");
    rig.mail.want(TESTER);
    await rig.wait(5 * MINUTE);
    expect(rig.since()).toEqual(["no-rights"]);
    rig.mail.rights();
    expect(rig.since()).toEqual([
      "beat",
      "claim reviewer",
      "catchup reviewer",
      "receipt reviewer",
      "claim tester",
    ]);
  });

  test("whose promise fails before its answer has not got the item, and gets it again", async () => {
    const rig = new Rig();
    rig.onGive = () => Promise.reject(new Error("the disk is full"));
    rig.holds(1);
    rig.onGive = () => {};
    await rig.wait(5 * SECOND);
    expect(rig.logged).toEqual([
      "error: role reviewer of ACME: give failed: Error: the disk is full",
    ]);
    expect(rig.since()).toEqual(["give m1"]);
  });

  for (const [what, fails] of [
    [
      "in its first line",
      async () => {
        throw new Error("no queue");
      },
    ],
    [
      "in a call that it waits for",
      async () => {
        await Promise.reject(new Error("no queue"));
      },
    ],
  ] as const) {
    test(`whose promise fails ${what} gets no later message before that one`, async () => {
      const rig = new Rig(10).holds();
      rig.onGive = () => {
        rig.onGive = async () => {};
        return fails();
      };
      rig.mail.push(REVIEWER.role, 7n);
      rig.answer("catchup", page([1, 2, 3])).since();
      await rig.wait(5 * SECOND - 1);
      expect([rig.given.length, rig.since()]).toEqual([1, []]);
      await rig.wait(1);
      expect(rig.since()).toEqual(["give m1", "give m2", "give m3"]);
    });
  }

  test("whose promise fails after its answer keeps that answer", async () => {
    const rig = new Rig();
    rig.onGive = async ({ answer }) => {
      answer("handled");
      throw new Error("the page is closed");
    };
    rig.holds(1);
    rig.answer("receipt", DONE);
    await rig.wait(5 * SECOND);
    expect(rig.since()).toEqual([]);
    expect(rig.sent.filter(({ request }) => request.verb === "receipt")).toHaveLength(1);
    expect(rig.logged).toHaveLength(1);
  });

  test("that throws at a word of the session does not stop the heartbeat", async () => {
    const rig = new Rig();
    rig.onTell = () => {
      throw new Error("no page is open");
    };
    rig.mail.up();
    await rig.wait(3 * MINUTE);
    rig.since();
    await rig.wait(30 * SECOND);
    expect(rig.since()).toEqual(["beat", "beat"]);
  });

  test("that ends the program inside a word is told nothing more, and nothing goes out", () => {
    const rig = new Rig();
    rig.onTell = () => rig.mail.crash();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.answer("claim", HELD);
    expect(rig.since()).toEqual(["beat", "claim reviewer", "reviewer held"]);
  });

  test("that throws at a word stops nothing", () => {
    const rig = new Rig();
    rig.onTell = () => {
      throw new Error("no page is open");
    };
    rig.holds(1);
    expect(rig.given).toHaveLength(1);
  });
});

test("a request that a connection refuses to send goes again after its wait", async () => {
  const rig = new Rig();
  rig.onSend = () => {
    throw new Error("the connection is closed");
  };
  rig.mail.want(REVIEWER);
  rig.mail.up();
  rig.onSend = () => {};
  await rig.wait(5 * SECOND);
  expect(rig.sent.map(({ request }) => request.verb)).toEqual(["claim"]);
});

test("rule 13: the line of a call that outlives its hold names the epoch of that hold, also when it ends", async () => {
  const rig = new Rig().holds(1);
  void rig.mail.release(REVIEWER, "release");
  await rig.wait(11 * SECOND);
  rig.answer("release", DONE);
  await rig.wait(2 * MINUTE);
  rig.mail.want(REVIEWER);
  rig.answer("read", { result: "no_lease" });
  rig.answer("claim", { result: "held", holder_epoch: 8n });
  rig.given[0]?.answer("handled");
  const since = "since 2027-01-15T08:00:00.000Z";
  expect(rig.logged).toEqual([
    `info: role reviewer of ACME (epoch 7) waits for its host ${since}`,
    `info: role reviewer of ACME (epoch 7) moves again. It waited for its host ${since}`,
  ]);
});

test("a log that throws stops no role", async () => {
  const rig = new Rig().holds(1);
  rig.onLog = () => {
    throw new Error("the disk is full");
  };
  await rig.wait(3 * MINUTE);
  expect(rig.logged).toHaveLength(1);
  rig.since();
  rig.given[0]?.answer("handled");
  expect(rig.since()).toEqual(["receipt reviewer"]);
});

test("a role that stands still is one line, and one more when it moves", async () => {
  const rig = new Rig().holds(1);
  await rig.wait(3 * MINUTE);
  rig.given[0]?.answer("handled");
  expect(rig.logged).toEqual([
    "info: role reviewer of ACME (epoch 7) waits for its host since 2027-01-15T08:00:00.000Z",
    "info: role reviewer of ACME (epoch 7) moves again. It waited for its host since 2027-01-15T08:00:00.000Z",
  ]);
});

describe("a release", () => {
  test("is taken once the service has it", async () => {
    const rig = new Rig().holds();
    const taken = rig.mail.release(REVIEWER, "hand_back");
    rig.answer("release", DONE);
    expect(await taken).toBe("taken");
  });

  test("of a role that the session never had is taken at once", async () => {
    expect(await new Rig().mail.release(REVIEWER, "release")).toBe("taken");
  });

  test("is taken though the host asks for the role again before the answer", async () => {
    const rig = new Rig().holds();
    const taken = rig.mail.release(REVIEWER, "release");
    rig.mail.want(REVIEWER);
    rig.answer("release", DONE);
    expect(rig.since()).toEqual(["release reviewer", "claim reviewer"]);
    expect(await taken).toBe("taken");
  });

  test("rule 15: after a claim that was told to wait is taken once a read 5 seconds later finds nobody", async () => {
    const rig = new Rig().holds();
    rig.mail.down();
    rig.mail.up();
    rig.beats.at(-1)?.answer({ result: "stands" });
    rig.answer("claim", { result: "unavailable", retry_after_ms: 60_000 });
    const taken = rig.mail.release(REVIEWER, "release");
    rig.answer("release", DONE).answer("read", { result: "no_lease" }).since();
    await rig.wait(5 * SECOND - 1);
    expect(rig.since()).toEqual([]);
    await rig.wait(1);
    expect(rig.since()).toEqual(["read reviewer"]);
    rig.answer("read", { result: "no_lease" });
    expect(await taken).toBe("taken");
  });

  test("after the end of the program goes nowhere, and is not taken", async () => {
    const rig = new Rig().holds();
    rig.mail.crash();
    expect(await rig.mail.release(REVIEWER, "release")).toBe("going-on");
  });

  test("of a claim without an answer is not taken while a read can still say that it won", async () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.beats.at(-1)?.answer({ result: "stands" });
    let said = "";
    void rig.mail.release(REVIEWER, "release").then((word) => {
      said = word;
    });
    await rig.wait(5 * SECOND);
    expect([rig.since(), said]).toEqual([["beat", "claim reviewer", "read reviewer"], ""]);
    const holder = {
      session: "s1",
      client_instance_id: "p1",
      holder_state: "live" as const,
      last_seen: 0,
      handed_back: false,
    };
    rig.answer("read", { result: "lease", holder, holder_epoch: 7n });
    await rig.wait(1);
    expect([rig.since().slice(-1), said]).toEqual([["release reviewer"], ""]);
    rig.answer("release", DONE);
    await rig.wait(1);
    expect(said).toBe("taken");
  });

  test("goes on after 11 seconds without an answer", async () => {
    const rig = new Rig().holds();
    let said = "";
    void rig.mail.release(REVIEWER, "release").then((word) => {
      said = word;
    });
    await rig.wait(11 * SECOND - 1);
    expect(said).toBe("");
    await rig.wait(1);
    expect(said).toBe("going-on");
    rig.since();
    await rig.wait(MINUTE);
    expect(rig.since()).toContain("release reviewer");
  });
});

describe("the end of the program", () => {
  test("E1: an open call has 9 seconds, and the session's end is said in the tenth, until it is heard", async () => {
    const rig = new Rig().holds(1);
    let ended = false;
    void rig.mail.close().then(() => {
      ended = true;
    });
    await rig.wait(8_999);
    expect(rig.since()).toEqual([]);
    await rig.wait(101);
    expect(rig.since()).toEqual(["end"]);
    await rig.wait(250);
    expect(rig.since()).toEqual(["end"]);
    rig.beats.at(-1)?.answer({ result: "ended" });
    await rig.wait(1);
    expect(ended).toBe(true);
    await rig.wait(10 * MINUTE);
    expect(rig.since()).toEqual([]);
  });

  test("E1: a release while only the end of the presence is open answers that it goes on", async () => {
    const rig = new Rig().holds();
    void rig.mail.close();
    await rig.wait(1);
    expect(rig.since()).toEqual(["end"]);
    const said: string[] = [];
    for (const role of [REVIEWER, TESTER]) {
      void rig.mail.release(role, "release").then((word) => said.push(word));
    }
    await rig.wait(1);
    expect([said, rig.since()]).toEqual([["going-on", "going-on"], []]);
  });

  for (const isCrash of [true, false]) {
    test(`E1: what the host says while ${isCrash ? "a crash" : "the end"} drops an open request starts nothing more`, async () => {
      const rig = new Rig().holds();
      rig.mail.want(TESTER);
      rig.answer("claim", HELD, TESTER.role).answer("catchup", page([]), TESTER.role);
      void rig.mail.holder(REVIEWER);
      expect(rig.since().at(-1)).toBe("read reviewer");
      const said: string[] = [];
      rig.onDrop = () => {
        rig.onDrop = () => {};
        for (const role of [REVIEWER, TESTER, PLANNER]) {
          void rig.mail.release(role, "release").then((word) => said.push(word));
          void rig.mail.holder(role).then((word) => said.push(String(word)));
          rig.mail.want(role);
        }
      };
      if (isCrash) rig.mail.crash();
      else void rig.mail.close();
      await rig.wait(1);
      expect(rig.since()).toEqual(isCrash ? [] : ["end"]);
      expect(said.sort()).toEqual([...Array(3).fill("going-on"), ...Array(3).fill("not-known")]);
    });
  }

  test("E1: a question that is open when the roles end is answered then, and not with the presence", async () => {
    const rig = new Rig().holds();
    const said: unknown[] = [];
    void rig.mail.holder(TESTER).then((word) => said.push(word));
    void rig.mail.close();
    await rig.wait(1);
    expect([said, rig.since().at(-1)]).toEqual([["not-known"], "end"]);
  });

  test("rule 8: with less than 200 ms from the host, the end asks again each quarter of them", async () => {
    for (const withinMs of [0, 4, 40, 100]) {
      const rig = new Rig();
      rig.mail.want(REVIEWER);
      rig.mail.up();
      void rig.mail.release(REVIEWER, "release");
      rig.since();
      let isOver = false;
      void rig.mail.close(withinMs).then(() => {
        isOver = true;
      });
      const quarters: number[] = [];
      for (let step = 0; step < 40; step += 1) {
        if (rig.since().includes("read reviewer")) quarters.push(step / 10);
        await rig.wait(withinMs / 40);
      }
      expect([withinMs, quarters]).toEqual([withinMs, withinMs === 0 ? [0] : [0, 1, 2]]);
      expect(isOver).toBe(true);
    }
  });

  test("EN3: with 250 ms from the host, a call that never ends leaves the presence its share", async () => {
    const rig = new Rig().holds(1);
    let ended = false;
    void rig.mail.close(250).then(() => {
      ended = true;
    });
    await rig.wait(99);
    expect(rig.since()).toEqual([]);
    await rig.wait(1);
    expect([rig.since(), ended]).toEqual([["end"], false]);
    await rig.wait(150);
    expect(ended).toBe(true);
  });

  test("EN3: with a second from the host, a receipt goes out if its answer can still come", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.close(SECOND);
    await rig.wait(399);
    rig.given[0]?.answer("handled");
    await rig.wait(200);
    expect(rig.since()).toEqual(["receipt reviewer"]);
    await rig.wait(1);
    expect(rig.since()).toEqual(["end"]);
  });

  test("E1: a receipt that is open has its answer first", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.close();
    rig.given[0]?.answer("handled");
    await rig.wait(SECOND);
    expect(rig.since()).toEqual(["receipt reviewer"]);
    rig.answer("receipt", DONE);
    await rig.wait(1);
    expect(rig.since()).toEqual(["end"]);
  });

  test("E1: a receipt without an answer does not hold up the end, and does not go again after it", async () => {
    const rig = new Rig().holds(1, 2);
    rig.given[0]?.answer("handled");
    await rig.wait(SECOND / 5);
    void rig.mail.close();
    await rig.wait(8_900);
    rig.given[1]?.answer("handled");
    const again = ["receipt reviewer", "receipt reviewer"];
    expect(rig.since()).toEqual(["receipt reviewer", ...again]);
    await rig.wait(MINUTE);
    expect(rig.since()).toEqual(["end", "end", "end"]);
  });

  for (const [isLetGo, within] of [
    [false, 10 * SECOND],
    [true, 10 * SECOND],
    [false, SECOND],
    [true, SECOND],
  ] as const) {
    const what = isLetGo ? "a release and the end" : "the end";
    test(`E1: with a claim that can have won, ${what} of ${within / SECOND} s asks who has the role and sends what is owed`, async () => {
      const rig = new Rig().holds(1);
      void rig.mail.holder(REVIEWER);
      rig.answer("read", { result: "no_lease" });
      rig.given[0]?.answer("handled");
      if (isLetGo) void rig.mail.release(REVIEWER, "release");
      void rig.mail.close(within);
      expect(rig.since()).toEqual(["read reviewer", "claim reviewer", "read reviewer"]);
      rig.answer("read", { result: "lease", holder: ME, holder_epoch: 8n });
      expect(rig.since()).toEqual(["receipt reviewer"]);
      expect(rig.sent.at(-1)?.request.request).toMatchObject({ holder_epoch: 8n, copy: "m1" });
      rig.answer("receipt", DONE);
      if (isLetGo) {
        expect(rig.since()).toEqual(["release reviewer"]);
        rig.answer("release", DONE);
      }
      await rig.wait(1);
      expect(rig.since()).toEqual(["end"]);
    });
  }

  for (const mode of ["release", "hand_back"] as const) {
    for (const within of [SECOND, 5 * SECOND, 10 * SECOND, undefined]) {
      const bound = within === undefined ? "no bound" : `${within / SECOND} seconds`;
      test(`E1: a ${mode} that waits for an open call goes out before the end, with ${bound} for it`, async () => {
        const rig = new Rig().holds(1, 2);
        rig.given[1]?.answer("handled");
        rig.answer("receipt", DONE).since();
        void rig.mail.release(REVIEWER, mode);
        const from = rig.clock.now();
        const closed = rig.mail.close(within).then(() => rig.clock.now() - from);
        while (rig.seen.length === 0) await rig.wait(10);
        expect(rig.since()).toEqual(["release reviewer"]);
        expect(rig.sent.at(-1)?.request.request).toMatchObject({ holder_epoch: 7n, mode });
        rig.answer("release", DONE);
        await rig.wait(1);
        expect(rig.since()).toEqual(["end"]);
        rig.beats.at(-1)?.answer({ result: "ended" });
        await rig.wait(1);
        expect(await closed).toBeLessThan(within ?? 10 * SECOND);
      });
    }
  }

  for (const [what, claimOut] of [
    [
      "after lost leases",
      (rig: Rig) => {
        rig.holds();
        void rig.mail.holder(REVIEWER);
        rig.answer("read", { result: "no_lease" });
      },
    ],
    [
      "the first one",
      (rig: Rig) => {
        rig.mail.want(REVIEWER);
        rig.mail.up();
      },
    ],
  ] as const) {
    for (const mode of ["release", "hand_back"] as const) {
      test(`E1: a ${mode} and the end with nothing owed, while a claim can have won, ${what}`, async () => {
        const rig = new Rig();
        claimOut(rig);
        rig.since();
        void rig.mail.release(REVIEWER, mode);
        rig.beats.at(-1)?.answer({ result: "stands" });
        await rig.wait(SECOND / 2);
        void rig.mail.close();
        expect(rig.since()).toEqual(["read reviewer"]);
        rig.answer("read", { result: "lease", holder: ME, holder_epoch: 8n });
        expect(rig.since()).toEqual(["release reviewer"]);
        expect(rig.sent.at(-1)?.request.request).toMatchObject({ holder_epoch: 8n, mode });
        rig.answer("release", DONE);
        await rig.wait(1);
        expect(rig.since()).toEqual(["end"]);
      });
    }
  }

  test("E1: a claim that is about to go when the host ends the program inside a call goes no more", async () => {
    const rig = new Rig().holds();
    rig.mail.want(REVIEWER);
    expect(rig.since()).toEqual(["claim reviewer"]);
    rig.mail.take(REVIEWER, 8n);
    rig.onTell = () => void rig.mail.close();
    rig.since();
    const holder = { ...ME, session: "s2" };
    rig.answer("claim", { result: "refused", reason: "held_by_other", holder });
    await rig.wait(SECOND);
    const said = rig.since();
    expect(said.slice(0, 2)).toEqual(["reviewer lost", "end"]);
    expect(said).not.toContain("claim reviewer");
  });

  test("E1: a release waits for the receipt of a word that came late in the end", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.release(REVIEWER, "release");
    void rig.mail.close();
    await rig.wait(8_950);
    rig.given[0]?.answer("handled");
    await rig.wait(300);
    expect(rig.since()).toEqual(["receipt reviewer"]);
    rig.answer("receipt", DONE);
    expect(rig.since()).toEqual(["release reviewer"]);
    await rig.wait(400);
    expect(rig.since()).toEqual(["end", "end"]);
  });

  test("E1: a release without an answer goes again within the end", async () => {
    const rig = new Rig().holds();
    void rig.mail.release(REVIEWER, "release");
    void rig.mail.close();
    await rig.wait(5 * SECOND);
    expect(rig.since()).toEqual(["release reviewer", "release reviewer"]);
    rig.answer("release", DONE);
    await rig.wait(1);
    expect(rig.since()).toEqual(["end"]);
  });

  test("E1: a claim by force during it goes nowhere, and a claim without an answer holds it up no longer than its bound", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.holder(REVIEWER);
    rig.answer("read", { result: "no_lease" });
    rig.given[0]?.answer("handled");
    void rig.mail.close();
    rig.mail.take(REVIEWER);
    await rig.wait(MINUTE);
    const eachSecond = Array.from({ length: 9 }, () => "read reviewer");
    const asked = ["read reviewer", "claim reviewer", ...eachSecond, "read reviewer"];
    expect(rig.since()).toEqual([...asked, "end", "end", "end"]);
  });

  test("a session that was never announced, or whose rights are gone, has nothing to wait for", async () => {
    const never = new Rig();
    never.mail.want(REVIEWER);
    await never.mail.close();
    expect(never.since()).toEqual([]);
    const gone = new Rig().holds(1);
    gone.mail.down();
    gone.mail.noRights();
    await gone.mail.close();
    expect(gone.since()).toEqual(["no-rights"]);
  });

  test("E1: a role that is named during it is not claimed, and the end is said in time", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.close(SECOND);
    rig.mail.want(TESTER);
    await rig.wait(400);
    await rig.wait(MINUTE);
    expect(rig.since()).toEqual(["end", "end", "end"]);
  });

  test("E1: an end that is answered after the next one went out ends it", async () => {
    const rig = new Rig().holds();
    let ended = false;
    void rig.mail.close().then(() => {
      ended = true;
    });
    await rig.wait(300);
    rig.beats.at(-2)?.answer({ result: "ended" });
    await rig.wait(1);
    expect([rig.since(), ended]).toEqual([["end", "end"], true]);
  });

  test("E4: an end that is refused is told in the log, and ends it", async () => {
    const rig = new Rig().holds();
    void rig.mail.close();
    await rig.wait(300);
    rig.beats.at(-2)?.answer({ result: "refused", code: "no_session" });
    await rig.wait(MINUTE);
    expect(rig.since()).toEqual(["end", "end"]);
    expect(rig.logged).toHaveLength(1);
    expect(rig.logged[0]).toContain("no_session");
  });

  test("E1: a connection that comes back within the bound still says the end", async () => {
    const rig = new Rig().holds();
    rig.mail.down();
    void rig.mail.close();
    await rig.wait(SECOND);
    expect(rig.since()).toEqual([]);
    rig.mail.up();
    expect(rig.since()).toEqual(["end"]);
  });

  test("E1: it has a bound though nothing answers", async () => {
    const rig = new Rig().holds(1);
    let ended = false;
    void rig.mail.close().then(() => {
      ended = true;
    });
    await rig.wait(9_999);
    expect(ended).toBe(false);
    await rig.wait(1);
    expect(ended).toBe(true);
  });

  test("after it nothing goes out, and a question is answered as not known", async () => {
    const rig = new Rig().holds(1);
    const open = rig.mail.holder(TESTER);
    rig.mail.crash();
    rig.since();
    rig.mail.want(REVIEWER);
    rig.mail.take(TESTER);
    rig.mail.up();
    rig.mail.want({ role: "planner", project: "ACME" });
    rig.mail.push("reviewer", 7n);
    rig.given[0]?.answer("handled");
    expect(rig.clock.waiting).toBe(0);
    expect([await open, await rig.mail.holder(REVIEWER)]).toEqual(["not-known", "not-known"]);
    await rig.wait(10 * MINUTE);
    expect(rig.since()).toEqual([]);
  });
});

describe("a word of the host from inside a callback", () => {
  const once = (rig: Rig, kind: string, act: () => void) => {
    rig.onTell = (_role, heard) => {
      if (heard !== kind) return;
      rig.onTell = () => {};
      act();
    };
  };

  test("K19: after its last release no held comes that was due before it", () => {
    const rig = new Rig();
    once(rig, "held", () => {
      void rig.mail.release(REVIEWER, "release");
      rig.mail.want(REVIEWER);
      void rig.mail.release(REVIEWER, "release");
    });
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.answer("claim", HELD);
    expect(rig.since().filter((what) => what === "reviewer held")).toHaveLength(1);
  });

  for (const ends of ["release", "close"] as const) {
    test(`E1: a ${ends} inside the word that the service answers again stops the message behind it`, async () => {
      const rig = new Rig();
      rig.mail.want(REVIEWER);
      rig.mail.up();
      rig.answer("claim", HELD);
      await rig.wait(2 * MINUTE + 1);
      expect(rig.since()).toContain("reviewer silent");
      once(rig, "answers", () => {
        if (ends === "close") void rig.mail.close(SECOND);
        else void rig.mail.release(REVIEWER, "release");
      });
      rig.answer("catchup", page([1]));
      await rig.wait(SECOND);
      const seen = rig.since();
      expect(seen).toContain("reviewer answers");
      expect(seen).not.toContain("give m1");
    });
  }

  test("E1: a release inside a line of the log stops the message behind it", async () => {
    const rig = new Rig().holds(1, 2);
    await rig.wait(2 * MINUTE - 5 * SECOND);
    rig.given[1]?.answer("not-now");
    rig.since();
    rig.onLog = () => {
      rig.onLog = () => {};
      void rig.mail.release(REVIEWER, "release");
    };
    await rig.wait(5 * SECOND);
    expect(rig.logged).toHaveLength(1);
    expect(rig.since()).not.toContain("give m2");
  });

  test("rule 9: no message goes to the host once the sending of a request has broken the connection", async () => {
    const rig = new Rig().holds(1, 2);
    rig.given[0]?.answer("handled");
    rig.given[1]?.answer("not-now");
    expect(rig.since()).toEqual(["receipt reviewer"]);
    rig.onSend = () => {
      rig.onSend = () => {};
      rig.mail.down();
    };
    await rig.wait(5 * SECOND);
    expect(rig.since()).toEqual(["receipt reviewer"]);
  });

  test("E1: a release inside the line about a request that could not be sent stops the message behind it", async () => {
    const rig = new Rig().holds(1, 2);
    rig.given[0]?.answer("handled");
    rig.given[1]?.answer("not-now");
    rig.since();
    rig.onSend = () => {
      rig.onSend = () => {};
      throw new Error("the socket is gone");
    };
    rig.onLog = () => {
      rig.onLog = () => {};
      void rig.mail.release(REVIEWER, "release");
    };
    await rig.wait(5 * SECOND);
    expect(rig.since()).not.toContain("give m2");
  });

  test("A3: new rights reach every role, also where the connection breaks at the first", async () => {
    const rig = new Rig();
    const roles = [REVIEWER, TESTER];
    for (const { role } of roles) rig.mail.want({ role, project: "ACME" });
    rig.mail.up();
    for (const { role } of roles) {
      rig.answer("claim", { result: "refused", reason: "not_allowed" }, role);
      rig.answer("read", { result: "not_allowed" }, role);
    }
    await rig.wait(100);
    rig.onSend = () => {
      rig.onSend = () => {};
      throw new Error("the socket is gone");
    };
    rig.onLog = () => {
      rig.onLog = () => {};
      rig.mail.down();
    };
    rig.mail.rights();
    await rig.wait(100);
    rig.since();
    rig.mail.up();
    expect(rig.since()).toContain("claim tester");
  });

  test("A5: rights that end reach every role, also where the connection breaks at the first", async () => {
    const rig = new Rig().holds();
    rig.mail.want(TESTER);
    rig.onDrop = () => {
      rig.onDrop = () => {};
      rig.mail.down();
    };
    rig.mail.noRights();
    await rig.wait(3 * MINUTE);
    expect(rig.since().filter((what) => what.endsWith("er silent"))).toEqual([]);
  });

  test("E1: a connection that is back while the roles hear of its end leaves none of them behind", async () => {
    const rig = new Rig();
    const roles = [REVIEWER, TESTER];
    for (const role of roles) rig.mail.want(role);
    rig.mail.up();
    for (const { role } of roles) rig.answer("claim", HELD, role);
    rig.answer("catchup", page([1]), TESTER.role);
    rig.onDrop = () => {
      rig.onDrop = () => {};
      rig.mail.up();
    };
    rig.mail.down();
    rig.given[0]?.answer("handled");
    void rig.mail.close(SECOND);
    await rig.wait(599);
    expect(rig.since()).not.toContain("end");
    await rig.wait(1);
    expect(rig.since()).toContain("end");
  });

  for (const kind of ["up", "rights"] as const) {
    test(`rule 9: no message from before a break reaches the host where ${kind} finds the connection gone again`, async () => {
      const rig = new Rig().holds(1, 2, 3);
      rig.given[1]?.answer("not-now");
      rig.given[2]?.answer("not-now");
      if (kind === "up") rig.mail.down();
      rig.onSend = () => {
        rig.onSend = () => {};
        throw new Error("the socket is gone");
      };
      rig.onLog = () => {
        rig.onLog = () => {};
        rig.mail.down();
        rig.since();
        rig.given[0]?.answer("not-now");
      };
      rig.mail[kind]();
      expect(rig.logged).toHaveLength(1);
      await rig.wait(MINUTE);
      expect(rig.since()).toEqual([]);
    });
  }

  test("rule 9: a connection that breaks at the first role it reaches brings no call of the next", async () => {
    const rig = new Rig().holds();
    rig.mail.want(TESTER);
    rig.mail.down();
    rig.since();
    rig.onSend = () => {
      rig.onSend = () => {};
      rig.mail.down();
    };
    rig.mail.up();
    expect(rig.since().filter((what) => what.endsWith("tester"))).toEqual([]);
  });

  const losesAtTheClose = async (rig: Rig, inside: () => void) => {
    const at = 2 * MINUTE;
    rig.clock.setTimer(at, () => {
      once(rig, "lost", inside);
      void rig.mail.close(SECOND);
    });
    rig.holds();
    await rig.wait(at - 6 * SECOND);
    return async () => {
      await rig.wait(SECOND);
      rig.mail.push(REVIEWER.role, 7n);
      rig.answer("catchup", { result: "superseded" }, REVIEWER.role);
    };
  };

  test("rule 16: a claim by force of another role does not go once the end has begun", async () => {
    const rig = new Rig();
    const supersede = await losesAtTheClose(rig, () => void rig.mail.holder(TESTER));
    await supersede();
    void rig.mail.holder(TESTER);
    rig.mail.take(TESTER, 7n);
    rig.since();
    await rig.wait(5 * SECOND);
    const seen = rig.since();
    expect(seen).toContain("reviewer lost");
    expect(seen).not.toContain("claim tester");
  });

  test("rule 15: a close inside a close leaves another role the 10 seconds of the end", async () => {
    const rig = new Rig();
    const supersede = await losesAtTheClose(rig, () => void rig.mail.close());
    rig.mail.want(TESTER);
    void rig.mail.release(TESTER, "release");
    await supersede();
    await rig.wait(4 * SECOND);
    rig.answer("read", { result: "no_lease" }, TESTER.role).since();
    await rig.wait(SECOND + 200);
    const seen = rig.since();
    expect(seen).toContain("reviewer lost");
    expect(seen).toContain("read tester");
    expect(seen).not.toContain("end");
  });

  test("rule 16: a close inside a close does not judge a role that has not come to rest yet", async () => {
    const rig = new Rig();
    rig.clock.setTimer(5 * SECOND, () => {
      once(rig, "lost", () => void rig.mail.close());
      void rig.mail.close(SECOND);
    });
    const roles = [REVIEWER, TESTER];
    for (const role of roles) rig.mail.want(role);
    rig.mail.up();
    for (const { role } of roles) rig.answer("claim", HELD, role).answer("catchup", page([]), role);
    rig.mail.down();
    rig.mail.up();
    rig.answer("claim", HELD, REVIEWER.role);
    for (const { role } of roles) rig.answer("catchup", { result: "superseded" }, role);
    rig.since();
    await rig.wait(5 * SECOND + 200);
    const seen = rig.since();
    expect(seen).toContain("tester lost");
    expect(seen.lastIndexOf("read tester")).toBeGreaterThan(seen.indexOf("tester lost"));
    expect(seen).not.toContain("end");
  });

  test("K4: a claim by force that a break cuts off before it is sent goes on the next connection", async () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.answer("claim", HELD);
    void rig.mail.holder(REVIEWER);
    rig.mail.take(REVIEWER, 8n);
    rig.onDrop = (verb) => {
      if (verb !== "catchup") return;
      rig.onDrop = () => {};
      rig.mail.down();
    };
    await rig.wait(5 * SECOND);
    rig.mail.up();
    rig.answer("read", { result: "lease", holder: { ...ME, session: "s2" }, holder_epoch: 8n });
    const hard = rig.sent.filter(
      ({ request }) => request.verb === "claim" && request.request.mode === "hard"
    );
    expect(hard.length).toBeGreaterThan(0);
  });
});

describe("the program's end", () => {
  const HOLDER = {
    session: "s2",
    client_instance_id: "p1",
    holder_state: "live",
    last_seen: null,
    handed_back: false,
  } as const;
  const mine = (epoch: bigint) =>
    ({ result: "lease", holder: { ...HOLDER, session: "s1" }, holder_epoch: epoch }) as const;
  const text = ({ request: { verb, request } }: Sent) =>
    "holder_epoch" in request ? `${verb} ${request.holder_epoch}` : verb;

  for (const isKnown of [true, false]) {
    test(`E5: a connection that breaks again at ${isKnown ? "the receipt" : "the look"} it brings does not end the recovery`, async () => {
      const rig = new Rig().holds(1);
      if (!isKnown) {
        rig.mail.up();
      }
      rig.given[0]?.answer("handled");
      if (!isKnown) rig.answer("receipt", { result: "superseded" });
      rig.mail.down();
      void rig.mail.release(REVIEWER, "release");
      void rig.mail.close(SECOND);
      await rig.wait(700);
      rig.onSend = () => {
        rig.onSend = () => {};
        throw new Error("the socket is gone");
      };
      rig.onLog = () => {
        rig.onLog = () => {};
        rig.mail.down();
      };
      rig.since();
      rig.mail.up();
      expect(rig.since()).toEqual(["beat"]);
      await rig.wait(200);
      rig.mail.up();
      if (!isKnown) rig.answer("read", mine(8n));
      await rig.wait(1);
      rig.answer("receipt", DONE);
      await rig.wait(1);
      expect(rig.sent.map(text)).toContain(isKnown ? "release 7" : "release 8");
    });
  }

  test("E5: a heartbeat that finds the connection gone again does not end the recovery", async () => {
    const rig = new Rig().holds(1);
    rig.mail.down();
    rig.given[0]?.answer("handled");
    void rig.mail.release(REVIEWER, "release");
    void rig.mail.close(SECOND);
    await rig.wait(700);
    rig.onBeat = () => {
      rig.onBeat = () => {};
      throw new Error("the socket is gone");
    };
    rig.onLog = () => {
      rig.onLog = () => {};
      rig.mail.down();
    };
    rig.since();
    rig.mail.heartbeatUp();
    expect(rig.logged).toHaveLength(1);
    await rig.wait(200);
    expect(rig.since()).toEqual([]);
    rig.mail.up();
    rig.answer("receipt", DONE);
    await rig.wait(1);
    expect(rig.sent.map(text)).toContain("release 7");
  });

  test("E5: a role that acts again after a question to it is not judged in the middle of that", async () => {
    const rig = new Rig().holds();
    rig.mail.want(TESTER);
    rig.answer("claim", HELD, TESTER.role).answer("catchup", page([1]), TESTER.role);
    await rig.wait(100);
    rig.mail.down();
    rig.given[0]?.answer("handled");
    void rig.mail.release(TESTER, "release");
    void rig.mail.close(SECOND);
    await rig.wait(980);
    const now = rig.clock.now.bind(rig.clock);
    let passed = 0;
    rig.clock.now = () => now() + passed;
    rig.onBeat = () => {
      rig.onBeat = () => {};
      throw new Error("the socket is gone");
    };
    rig.onSend = ({ verb }) => {
      if (verb !== "release") return;
      rig.onSend = () => {};
      throw new Error("the socket is gone");
    };
    rig.onLog = () => {
      rig.onLog = () => {
        rig.onLog = () => {};
        void rig.mail.holder(REVIEWER);
        rig.mail.down();
      };
      void rig.mail.holder(TESTER);
      passed += 11;
    };
    rig.mail.up();
    expect(rig.logged).toHaveLength(2);
    await rig.clock.runUntil(now() + 3);
    rig.since();
    rig.mail.up();
    rig.answer("receipt", DONE, TESTER.role);
    expect(rig.since()).toEqual(["beat", "receipt tester", "release tester"]);
  });

  test("E5: receipt and release still go before the end on a connection that comes late", async () => {
    const rig = new Rig().holds(1);
    rig.mail.down();
    rig.given[0]?.answer("handled");
    void rig.mail.release(REVIEWER, "release");
    void rig.mail.close(1_000);
    await rig.wait(615);
    rig.seen.splice(0);
    rig.onSend = () => queueMicrotask(() => rig.answer("receipt", DONE).answer("release", DONE));
    rig.mail.up();
    await rig.wait(SECOND);
    const seen = rig.since();
    const order = ["receipt reviewer", "release reviewer", "end"].map((what) => seen.indexOf(what));
    expect(order).not.toContain(-1);
    expect(order).toEqual([...order].sort((a, b) => a - b));
  });

  test("E1: the release waits for an open receipt as long as the receipts have their share", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.release(REVIEWER, "release");
    void rig.mail.close();
    await rig.wait(8 * SECOND);
    rig.given[0]?.answer("handled");
    rig.since();
    await rig.wait(1_399);
    expect(rig.since()).not.toContain("release reviewer");
    await rig.wait(1);
    expect(rig.since()).toContain("release reviewer");
  });

  test("rule 16: where a late release is answered superseded, the end asks who has the role", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.release(REVIEWER, "release");
    rig.given[0]?.answer("handled");
    await rig.wait(10 * SECOND);
    expect(rig.since()).toContain("release reviewer");
    void rig.mail.close();
    rig.answer("release", { result: "superseded" });
    expect(rig.since()).toContain("read reviewer");
    rig.answer("read", { result: "lease", holder: ME, holder_epoch: 8n });
    expect(rig.since()).toContain("receipt reviewer");
  });

  test("E5: so does each of the two alone, and a receipt that had gone out before the break", async () => {
    for (const [isHandled, isLetGo, wasSent] of [
      [true, false, false],
      [true, false, true],
      [false, true, false],
    ]) {
      const rig = new Rig().holds(1);
      if (wasSent) rig.given[0]?.answer("handled");
      rig.mail.down();
      if (isHandled && !wasSent) rig.given[0]?.answer("handled");
      if (!isHandled) rig.given[0]?.answer("not-now");
      if (isLetGo) void rig.mail.release(REVIEWER, "release");
      void rig.mail.close(1_000);
      await rig.wait(615);
      rig.since();
      rig.mail.up();
      await rig.wait(SECOND);
      const seen = rig.since();
      const said = isHandled ? "receipt reviewer" : "release reviewer";
      expect(seen).toContain(said);
      expect(seen.indexOf("end")).toBeGreaterThan(seen.indexOf(said));
    }
  });

  test("E1: a receipt that the service told to wait does not hold up the end", async () => {
    const rig = new Rig().holds(1);
    rig.given[0]?.answer("handled");
    rig.answer("receipt", { result: "unavailable", retry_after_ms: MINUTE }).since();
    void rig.mail.close(1_000);
    await rig.wait(610);
    expect(rig.since()).toEqual(["end"]);
  });

  test("rule 16: a role that is let go goes, though the host names it again after the end has begun", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.release(REVIEWER, "release");
    void rig.mail.close(5 * SECOND);
    rig.mail.take(REVIEWER);
    rig.mail.want(REVIEWER);
    rig.given[0]?.answer("handled");
    rig.answer("receipt", DONE);
    expect(rig.since()).toContain("release reviewer");
  });

  test("rule 16: the release goes before the end, also where one of two receipts has its answer", async () => {
    for (const isAnswered of [true, false]) {
      const rig = new Rig().holds(1, 2);
      for (const { answer } of rig.given) answer("handled");
      void rig.mail.release(REVIEWER, "release");
      void rig.mail.close(1_000);
      await rig.wait(410);
      const [receipt] = rig.sent.filter(({ request }) => request.verb === "receipt");
      if (isAnswered) receipt?.answer(DONE);
      await rig.wait(2 * SECOND);
      const seen = rig.since();
      expect([isAnswered, seen.includes("release reviewer")]).toEqual([isAnswered, true]);
      expect(seen.indexOf("release reviewer")).toBeLessThan(seen.indexOf("end"));
    }
  });

  test("rule 16: a role that the host takes inside a word that the end brings is not claimed", async () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    await rig.wait(2 * MINUTE + 100);
    rig.since();
    rig.onTell = () => rig.mail.take(TESTER, 4n);
    void rig.mail.close(1_000);
    await rig.wait(3 * SECOND);
    expect(rig.since()).not.toContain("claim tester");
  });

  test("rule 16: nor is one that the host takes just before it closes, inside one word", async () => {
    const rig = new Rig();
    rig.onTell = () => {
      rig.onTell = () => {};
      rig.mail.take(REVIEWER, 9n);
      void rig.mail.close(1_000);
    };
    rig.holds();
    await rig.wait(3 * SECOND);
    expect(rig.sent.filter(({ request }) => request.verb === "claim")).toHaveLength(1);
  });

  test("rule 7: a claim by force that the host takes back inside the same word does not go", async () => {
    const rig = new Rig();
    rig.onTell = () => {
      rig.onTell = () => {};
      rig.mail.take(REVIEWER, 2n);
      void rig.mail.release(REVIEWER, "release");
    };
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.answer("claim", { result: "refused", reason: "held_by_other", holder: HOLDER });
    await rig.wait(SECOND);
    expect(rig.sent.filter(({ request }) => request.verb === "claim")).toHaveLength(1);
  });

  test("rule 7: nor does a claim that comes due with the word lost, where the host lets the role go inside it", async () => {
    const rig = new Rig().holds(1);
    rig.mail.want(REVIEWER);
    rig.given[0]?.answer("handled");
    rig.answer("receipt", { result: "superseded" });
    const claims = () => rig.sent.filter(({ request }) => request.verb === "claim").length;
    const before = claims();
    rig.onTell = () => void rig.mail.release(REVIEWER, "release");
    await rig.wait(5 * SECOND);
    expect(rig.since()).toContain("reviewer lost");
    expect(claims()).toBe(before);
  });

  test("after the end a word of the host sends nothing, and no timer keeps the program alive", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.close(SECOND);
    await rig.wait(2 * SECOND);
    rig.since();
    rig.given[0]?.answer("handled");
    expect([rig.since(), rig.clock.waiting]).toEqual([[], 0]);
  });

  test("nor does a word reach the host after a crash", () => {
    const rig = new Rig().holds(1);
    void rig.mail.release(REVIEWER, "release");
    rig.mail.crash();
    rig.mail.want(REVIEWER);
    expect(rig.since()).toEqual([]);
  });

  test("a request whose sending ends the program or its connection is dropped", () => {
    for (const ends of ["crash", "down"] as const) {
      const rig = new Rig();
      rig.onSend = () => rig.mail[ends]();
      rig.mail.want(REVIEWER);
      rig.mail.up();
      expect(rig.sent.map(({ dropped }) => dropped)).toEqual([true]);
    }
  });

  test("an open heartbeat is dropped with the program, and not before", () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.mail.down();
    const [beat] = rig.beats;
    expect(beat?.dropped).toBe(false);
    rig.mail.crash();
    expect(beat?.dropped).toBe(true);
  });

  test("only a refused end of the presence is a line about the end", async () => {
    const isAboutTheEnd = (rig: Rig) => rig.logged.some((text) => text.includes("the end of the"));
    const refused = { result: "refused", code: "session_unknown" } as const;
    for (const last of [refused, { result: "ended" } as const]) {
      const rig = new Rig().holds();
      rig.mail.heartbeatUp();
      rig.beats.at(-1)?.answer(refused);
      expect(isAboutTheEnd(rig)).toBe(false);
      void rig.mail.close(SECOND);
      await rig.wait(SECOND / 2);
      rig.beats.at(-1)?.answer(last);
      expect(isAboutTheEnd(rig)).toBe(last === refused);
    }
  });

  test("where the sending of one request breaks the connection, the next one does not go", () => {
    const rig = new Rig().holds(1);
    rig.mail.down();
    rig.given[0]?.answer("handled");
    rig.since();
    rig.onSend = () => rig.mail.down();
    rig.mail.up();
    expect(rig.since().filter((what) => what.endsWith(" reviewer"))).toHaveLength(1);
  });

  test("an end that is asked for after a crash, or again after an end, is there at once", async () => {
    const crashed = new Rig().holds(1);
    crashed.mail.crash();
    await crashed.mail.close();
    const ended = new Rig().holds();
    void ended.mail.close(SECOND);
    await ended.wait(2 * SECOND);
    await ended.mail.close();
    expect([crashed.clock.waiting, ended.clock.waiting]).toEqual([0, 0]);
  });

  test("P5: the end of the program is no answer of the service, so a silent role stays silent", async () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    await rig.wait(2 * MINUTE + SECOND);
    expect(rig.since()).toContain("reviewer silent");
    void rig.mail.close(SECOND);
    await rig.wait(SECOND);
    expect(rig.since()).not.toContain("reviewer answers");
  });

  test("E1: a role that the host names only during the end is not claimed", async () => {
    const rig = new Rig().holds(1);
    void rig.mail.close();
    rig.mail.want(TESTER);
    await rig.wait(SECOND);
    expect(rig.since()).not.toContain("claim tester");
  });

  test("P14: a role that is first named while the connection is away is silent after two minutes", async () => {
    const rig = new Rig().holds();
    rig.mail.down();
    rig.mail.want(TESTER);
    await rig.wait(2 * MINUTE);
    expect(rig.since()).toContain("tester silent");
    const line = rig.logged.find((text) => text.includes("role tester"));
    expect(line).toStartWith("error: role tester of ACME waits for an answer of the service since");
  });

  test("nor does a timer stay where the program crashes inside a word to the host", async () => {
    const rig = new Rig().holds(1);
    rig.onTell = () => rig.mail.crash();
    rig.answer("receipt", DONE);
    const taken = rig.mail.release(REVIEWER, "release");
    rig.mail.want(REVIEWER);
    expect(rig.since()).toContain("reviewer held");
    expect(await taken).toBe("going-on");
    expect(rig.clock.waiting).toBe(0);
  });

  test("rule 16: an end without any time asks once and ends", async () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    void rig.mail.release(REVIEWER, "release");
    let isOver = false;
    void rig.mail.close(0).then(() => {
      isOver = true;
    });
    await rig.wait(100);
    expect(isOver).toBe(true);
    expect(rig.sent.filter(({ request }) => request.verb === "read").length).toBeLessThan(2);
  });

  test("rule 16: a newer epoch is released though the release of the older one has no answer", async () => {
    const rig = new Rig().holds();
    rig.mail.down();
    rig.mail.up();
    void rig.mail.release(REVIEWER, "release");
    void rig.mail.close(1_000);
    rig.answer("read", mine(7n));
    await rig.wait(330);
    const [read] = rig.sent.filter(({ request }) => request.verb === "read").slice(-1);
    await rig.wait(80);
    read?.answer(mine(8n));
    await rig.wait(2 * SECOND);
    expect(rig.sent.map(text)).toContain("release 8");
  });

  test("K15: a claim of the library's own that wins after the word lost is given back at the end", async () => {
    const rig = new Rig().holds(1);
    rig.mail.down();
    rig.mail.up();
    rig.given[0]?.answer("handled");
    void rig.mail.close(1_000);
    rig.answer("receipt", { result: "superseded" });
    rig.answer("read", { result: "lease", holder: null, holder_epoch: 8n }).since();
    await rig.wait(250);
    rig.answer("read", mine(9n)).answer("receipt", DONE);
    await rig.wait(2 * SECOND);
    expect(rig.sent.map(text)).toContain("release 9");
    expect(rig.since()).not.toContain("reviewer held");
  });

  test("rule 16: a role that the host still wants brings no question at the end, where nothing is owed", async () => {
    const rig = new Rig().holds();
    rig.mail.down();
    rig.mail.up();
    rig.beats.at(-1)?.answer({ result: "stands" });
    rig.since();
    void rig.mail.close(5 * SECOND);
    await rig.wait(100);
    expect(rig.since()).toEqual(["end"]);
  });

  test("a second close can only shorten the end", async () => {
    for (const [first, second, over] of [
      [10_000, 1_000, 1_100],
      [1_000, 10_000, 1_000],
    ] as const) {
      const rig = new Rig().holds(1);
      let ended = 0;
      const count = () => {
        ended += 1;
      };
      void rig.mail.close(first).then(count);
      await rig.wait(100);
      void rig.mail.close(second).then(count);
      await rig.wait(over - 100 + 50);
      expect([first, ended]).toEqual([first, 2]);
    }
  });

  const releasedTwice = async (lookAfter: number) => {
    const rig = new Rig();
    const claims = () => rig.sent.filter(({ request }) => request.verb === "claim").length;
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.answer("claim", { result: "unavailable", retry_after_ms: lookAfter + 900 });
    await rig.wait(lookAfter);
    void rig.mail.release(REVIEWER, "release");
    await rig.wait(100);
    rig.answer("read", { result: "no_lease" });
    await rig.wait(300);
    rig.mail.want(REVIEWER);
    await rig.wait(600);
    expect(claims()).toBe(2);
    rig.answer("claim", { result: "unavailable", retry_after_ms: MINUTE });
    await rig.wait(100);
    const said: string[] = [];
    void rig.mail.release(REVIEWER, "release").then((word) => said.push(word));
    await rig.wait(100);
    rig.answer("read", mine(1n));
    await rig.wait(100);
    rig.answer("release", DONE);
    return { rig, said };
  };

  test("rule 15: a second release is taken once a read has named the epoch that it gives back", async () => {
    const { rig, said } = await releasedTwice(10 * SECOND);
    await rig.wait(0);
    expect(said).toEqual(["taken"]);
  });

  test("rule 15: a look five seconds after the first of two claims leaves open which one won the epoch that a later one names", async () => {
    const { rig, said } = await releasedTwice(5 * SECOND);
    await rig.wait(4_500);
    expect(said).toEqual([]);
    await rig.wait(200);
    rig.answer("read", { result: "lease", holder: null, holder_epoch: 1n });
    await rig.wait(0);
    expect(said).toEqual(["taken"]);
  });
});

describe("rule 15: when the host hears taken", () => {
  const WAITS = { result: "unavailable", retry_after_ms: MINUTE } as const;
  const NOBODY = { result: "no_lease" } as const;
  const ours = (epoch: bigint) => {
    const holder = {
      session: "s1",
      client_instance_id: "p1",
      holder_state: "live",
      last_seen: null,
      handed_back: false,
    } as const;
    return { result: "lease", holder, holder_epoch: epoch } as const;
  };
  const claimed = async (...answers: readonly RoleAnswer[]) => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.beats.at(-1)?.answer({ result: "stands" });
    for (const answer of answers) {
      rig.answer("claim", answer);
      if (answer !== answers.at(-1)) await rig.wait(SECOND);
    }
    await rig.wait(100);
    const said: string[] = [];
    void rig.mail.release(REVIEWER, "release").then((word) => said.push(word));
    await rig.wait(0);
    rig.since();
    return { rig, said };
  };

  test("a look that went out less than 5 seconds after the claim settles nothing, though it is answered later", async () => {
    const { rig, said } = await claimed(WAITS);
    await rig.wait(4_950);
    rig.answer("read", NOBODY);
    await rig.wait(0);
    expect([said, rig.since()]).toEqual([[], ["read reviewer"]]);
    rig.answer("read", NOBODY);
    await rig.wait(0);
    expect(said).toEqual(["taken"]);
  });

  test("nor does one that finds nobody at once: the next goes 5 seconds after the claim", async () => {
    const { rig, said } = await claimed(WAITS);
    rig.answer("read", NOBODY);
    await rig.wait(4_899);
    expect([said, rig.since()]).toEqual([[], []]);
    await rig.wait(1);
    expect([said, rig.since()]).toEqual([[], ["read reviewer"]]);
    rig.answer("read", NOBODY);
    await rig.wait(0);
    expect(said).toEqual(["taken"]);
  });

  test("a look that names a new epoch settles the only claim, and not one of two", async () => {
    for (const [answers, isAtOnce] of [
      [[WAITS], true],
      [[{ ...WAITS, retry_after_ms: SECOND }, WAITS], false],
    ] as const) {
      const { rig, said } = await claimed(...answers);
      rig.answer("read", ours(1n));
      await rig.wait(0);
      expect(rig.since()).toEqual(["release reviewer"]);
      rig.answer("release", DONE);
      await rig.wait(SECOND);
      expect([answers.length, said]).toEqual([answers.length, isAtOnce ? ["taken"] : []]);
      if (isAtOnce) continue;
      rig.answer("read", NOBODY);
      await rig.wait(5 * SECOND);
      rig.answer("read", NOBODY);
      await rig.wait(0);
      expect(said).toEqual(["taken"]);
    }
  });

  test("an answer that comes after the rights have changed settles nothing", async () => {
    const { rig, said } = await claimed();
    rig.mail.rights();
    rig.answer("claim", { result: "refused", reason: "not_allowed" });
    rig.answer("read", NOBODY);
    await rig.wait(4_800);
    expect(said).toEqual([]);
    await rig.wait(100);
    rig.answer("read", NOBODY);
    await rig.wait(0);
    expect(said).toEqual(["taken"]);
  });
});

test("E5, fifth play: a claim that never went out does not hold up the end", async () => {
  for (const withinMs of [SECOND, 5 * SECOND, MINUTE]) {
    const rig = new Rig();
    const over: number[] = [];
    const start = rig.clock.now();
    rig.onTell = () => {
      rig.onTell = () => {};
      rig.mail.rights();
      void rig.mail.release(REVIEWER, "release");
      void rig.mail.close(withinMs).then(() => over.push(rig.clock.now() - start));
    };
    rig.holds();
    rig.answer("release", DONE);
    for (let turn = 0; turn < 3; turn += 1) {
      for (const { end, answer } of rig.beats) answer({ result: end ? "ended" : "stands" });
      await rig.wait(10);
    }
    expect([withinMs, over.length]).toEqual([withinMs, 1]);
    expect(rig.sent.filter(({ request }) => request.verb === "claim")).toHaveLength(1);
  }
});

describe("the lease's independent facts", () => {
  for (const isLetGo of [false, true]) {
    for (const word of ["handled", "never"] as const) {
      test(`E5: an owed ${word === "handled" ? "receipt" : "refusal"} recovers an unknown epoch on a connection in end's share${isLetGo ? ", then releases it" : ""}`, async () => {
        const rig = new Rig().holds(1);
        rig.mail.down();
        rig.mail.up();
        const given = rig.given[0];
        if (given?.kind !== "copy") throw new Error("m1 never reached the host");
        given.answer(word);
        const verb = word === "handled" ? "receipt" : "refuse";
        rig.answer(verb, { result: "superseded" });
        rig.mail.down();
        if (isLetGo) void rig.mail.release(REVIEWER, "release");
        void rig.mail.close(SECOND);
        await rig.wait(700);
        rig.since();
        rig.mail.up();
        expect(rig.since()).toContain("read reviewer");
        rig.answer("read", { result: "lease", holder: ME, holder_epoch: 8n });
        expect(rig.since()).toContain(`${verb} reviewer`);
        const ending = rig.sent.filter(({ request }) => request.verb === verb).at(-1);
        expect(ending?.request.request).toMatchObject({ holder_epoch: 8n, copy: "m1" });
        rig.answer(verb, DONE);
        expect(rig.since().includes("release reviewer")).toBe(isLetGo);
        rig.mail.crash();
      });
    }
  }

  test("section 2: a named release pause keeps the presence end's reserved share", async () => {
    const rig = new Rig().holds();
    rig.mail.down();
    rig.mail.up();
    void rig.mail.release(REVIEWER, "release");
    await rig.wait(5 * SECOND);
    rig.answer("release", { result: "unavailable", retry_after_ms: MINUTE });
    const began = rig.clock.now();
    void rig.mail.close(10 * SECOND);
    rig.answer("read", { result: "lease", holder: ME, holder_epoch: 8n });
    await rig.wait(9_400);
    const end = rig.beats.find(({ end }) => end);
    expect(end?.at).toBe(began + 9_400);
    await rig.wait(300);
    end?.answer({ result: "ended" });
    await rig.wait(0);
    expect(rig.clock.now()).toBeLessThan(began + 10 * SECOND);
    rig.mail.crash();
  });

  test("rule 15: an older unobserved claim survives twelve minutes and cannot settle a newer claim", async () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.mail.down();
    await rig.wait(721 * SECOND);
    rig.mail.up();
    rig.mail.down();
    const taken: string[] = [];
    void rig.mail.release(REVIEWER, "release").then((word) => taken.push(word));
    rig.mail.up();
    rig.answer("read", { result: "lease", holder: ME, holder_epoch: 1n });
    rig.answer("release", DONE);
    await rig.wait(10);
    expect(taken).toEqual([]);
    rig.mail.crash();
  });

  test("C9: the host hears its hold is lost to a session that has lapsed while a newer wish waits, and that wish goes on", async () => {
    const rig = new Rig().holds(1);
    rig.mail.want(REVIEWER);
    rig.answer("claim", { result: "unavailable", retry_after_ms: 30 * MINUTE });
    await rig.wait(90 * SECOND);
    rig.answer("read", {
      result: "lease",
      holder: {
        ...ME,
        session: "s2",
        client_instance_id: "p2",
        holder_state: "unresponsive",
      },
      holder_epoch: 8n,
    });
    expect(rig.since()).toContain("reviewer lost");
    rig.given[0]?.answer("not-now");
    await rig.wait(30 * MINUTE - 90 * SECOND + 5 * SECOND);
    expect(rig.sent.filter(({ request }) => request.verb === "claim")).toHaveLength(3);
    rig.answer("claim", { result: "held", holder_epoch: 9n });
    expect(rig.since()).toContain("reviewer held");
    rig.mail.crash();
  });

  test("rule 11: heartbeat looks find and release a newer unwanted epoch while an older release has no answer", async () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    await rig.wait(5 * SECOND);
    rig.answer("claim", { result: "held", holder_epoch: 1n }).answer("catchup", page([]));
    void rig.mail.release(REVIEWER, "release");
    await rig.wait(90 * SECOND);
    expect(rig.sent.some(({ request }) => request.verb === "read")).toBe(true);
    rig.answer("read", { result: "lease", holder: ME, holder_epoch: 2n });
    await rig.wait(5 * SECOND);
    const releases = rig.sent.filter(({ request }) => request.verb === "release");
    expect(
      releases.some(
        ({ request }) => "holder_epoch" in request.request && request.request.holder_epoch === 2n
      )
    ).toBe(true);
    rig.mail.crash();
  });

  test("rule 11: the look goes also where a release goes again in the moment of the heartbeat", async () => {
    const rig = new Rig();
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.beats.at(-1)?.answer({ result: "stands" });
    await rig.wait(5 * SECOND);
    rig.answer("claim", { result: "held", holder_epoch: 1n }).answer("catchup", page([]));
    void rig.mail.release(REVIEWER, "release");
    await rig.wait(0);
    rig.answer("release", { result: "unavailable", retry_after_ms: 85 * SECOND }).since();
    await rig.wait(85 * SECOND);
    expect(rig.since()).toEqual(["beat", "release reviewer"]);
    rig.answer("release", { result: "unavailable", retry_after_ms: 90 * SECOND });
    await rig.wait(0);
    expect(rig.since()).toEqual(["read reviewer"]);
  });

  test("A8: a look from before a later refused claim does not answer that refusal", async () => {
    const rig = new Rig();
    rig.random = () => 0.8;
    rig.mail.want(REVIEWER);
    rig.mail.up();
    rig.mail.rights();
    rig.answer("claim", { result: "refused", reason: "not_allowed" });
    const old = rig.sent.filter(({ request }) => request.verb === "read").at(-1);
    rig.mail.want(REVIEWER);
    await rig.wait(5_010);
    rig.answer("claim", { result: "refused", reason: "not_allowed" });
    old?.answer({ result: "not_allowed" });
    await rig.wait(0);
    expect(rig.sent.filter(({ request }) => request.verb === "read")).toHaveLength(2);
    rig.answer("read", { result: "lease", holder: ME, holder_epoch: 7n });
    expect(rig.since()).toContain("release reviewer");
    rig.mail.crash();
  });

  test("K20: new rights bring the soft claim but no lost left over from a refusal", async () => {
    const rig = new Rig().holds();
    rig.mail.rights();
    rig.answer("claim", { result: "refused", reason: "not_allowed" });
    await rig.wait(10 * SECOND);
    rig.answer("read", { result: "lease", holder: null, holder_epoch: 9n });
    rig.since();
    rig.mail.rights();
    expect(rig.since()).toEqual(["beat", "claim reviewer"]);
    const claim = rig.sent.filter(({ request }) => request.verb === "claim").at(-1);
    expect(claim?.request.request).toMatchObject({ mode: "soft" });
    rig.mail.crash();
  });
});

test("rule 15: twenty-four hours without answers keep bounded requests, then a look settles the old doubt", async () => {
  const rig = new Rig();
  rig.mail.want(REVIEWER);
  rig.mail.up();
  await rig.wait(24 * 60 * MINUTE);
  const open = () => rig.sent.filter(({ dropped }) => !dropped).length;
  expect(open()).toBeLessThanOrEqual(33);
  for (let minute = 0; minute < 60; minute += 1) {
    rig.answer("claim", HELD);
    rig.answer("read", { result: "lease", holder: ME, holder_epoch: 7n });
    rig.answer("catchup", page([]));
    await rig.wait(MINUTE);
  }
  expect(open()).toBeLessThanOrEqual(33);
  rig.mail.crash();
});

test("C9: a newer empty epoch ends the hold the host knows while its wish waits", async () => {
  const rig = new Rig().holds(1);
  rig.mail.want(REVIEWER);
  rig.answer("claim", { result: "unavailable", retry_after_ms: 30 * MINUTE });
  await rig.wait(90 * SECOND);
  rig.answer("read", { result: "lease", holder: null, holder_epoch: 9n });
  expect(rig.since()).toContain("reviewer lost");
  rig.mail.crash();
});

test("section 2: the presence end keeps its share while only role rights are down", async () => {
  const rig = new Rig().holds(1);
  rig.mail.rightsEnd();
  rig.given[0]?.answer("handled");
  void rig.mail.release(REVIEWER, "release");
  const began = rig.clock.now();
  void rig.mail.close(SECOND);
  await rig.wait(600);
  expect(rig.beats.find(({ end }) => end)?.at).toBe(began + 600);
  rig.mail.crash();
});

for (const mode of ["release", "hand_back"] as const) {
  for (const other of [false, true]) {
    test(`section 2: after ${mode}, a look naming ${other ? "another session" : "nobody"} says no lost without a new wish`, async () => {
      const rig = new Rig().holds(1);
      void rig.mail.release(REVIEWER, mode);
      void rig.mail.holder(REVIEWER);
      await rig.wait(5 * SECOND);
      rig.since();
      rig.answer("read", {
        result: "lease",
        holder: other ? { ...ME, session: "s2", client_instance_id: "p2" } : null,
        holder_epoch: 9n,
      });
      expect(rig.since()).not.toContain("reviewer lost");
      rig.mail.crash();
    });
  }
}
