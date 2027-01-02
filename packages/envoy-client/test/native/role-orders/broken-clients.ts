import type { RoleLeaseHolder } from "@legion/contracts/envoy-native";
import type { RoleNotice } from "../../../src/native/host";
import type { RoleAnswer, RoleRequest } from "../../../src/native/role";
import type { RoleActorOptions } from "../../../src/native/role-actor";
import type { Order } from "./search";
import { HOLDS_IT, ME } from "./service";
import type { OrderEvent, OrderLibrary } from "./world";

type Change = (options: RoleActorOptions) => Partial<RoleActorOptions>;

interface BrokenClient {
  readonly breaks: Change;
  readonly order: Order;
  readonly fault: string;
}

const HELD: Order = ["want", "claim served"];
const PASSED_ON: Order = [...HELD, "other takes", "push", "read served"];
const AFTER_ANOTHER: Order = ["other takes", "other releases", ...HELD];
const WANTED_AGAIN: Order = [...PASSED_ON, "an old lease comes back", "want", "claim served"];
const FOUND_AGAIN: Order = [
  "a quarter of an hour",
  "an old lease comes back",
  "ask",
  "read served",
  "release told to wait long and carried out",
  "an old lease comes back",
  "ask",
  "read served",
];
const REFUSED_WITHOUT_A_NAME: Order = [
  "hidden session holds",
  "take blind",
  "read served",
  "claim served",
];
const SETTLED_BY_AGE: Order = [
  ...HELD,
  "hidden session holds",
  "ask",
  "read served",
  "want",
  "connection",
  "ask",
  "time",
];
const HELD_BACK: Order = ["hidden session holds", "want", "connection", "ask", "time"];
const TEN_SECONDS: Order = [
  "hidden session holds",
  "want",
  "connection",
  "time",
  "ask",
  "claim newest served",
  "time",
  "read served",
  "claim served",
];
const HANDED_BACK: Order = [
  ...HELD,
  "handled",
  "receipt served",
  "hand back",
  "release served",
  "take blind",
  "read served",
];

const hears =
  (change: (answer: RoleAnswer, request: RoleRequest) => RoleAnswer): Change =>
  ({ send }) => ({
    send: (request, answer) => send(request, (given) => answer(change(given, request))),
  });

const ANOTHER: RoleLeaseHolder = { ...HOLDS_IT, session: "s2", client_instance_id: "x" };

type Claim = Extract<RoleRequest, { readonly verb: "claim" }>["request"];

const claims =
  (change: (claim: Claim) => Claim): Change =>
  ({ send }) => ({
    send: (request, answer) =>
      request.verb === "claim"
        ? send({ ...request, request: change(request.request) }, answer)
        : send(request, answer),
  });

const swallows =
  (isSwallowed: (request: RoleRequest, nth: number) => boolean): Change =>
  ({ send }) => {
    const sent = new Map<string, number>();
    return {
      send: (request, answer) => {
        const nth = (sent.get(request.verb) ?? 0) + 1;
        sent.set(request.verb, nth);
        return isSwallowed(request, nth) ? () => {} : send(request, answer);
      },
    };
  };

const isWithoutEpoch = (request: RoleRequest): boolean =>
  request.verb === "claim" &&
  request.request.mode === "hard" &&
  request.request.if_epoch === undefined;

const claimsSoftlyInPlaceOfItsNextLook: Change = ({ name: { role, project }, send }) => {
  let isForced = false;
  return {
    send: (request, answer) => {
      if (!isForced || request.verb !== "read") {
        isForced = isWithoutEpoch(request);
        return send(request, answer);
      }
      isForced = false;
      const claim = { role, project, client_instance_id: ME.process, mode: "soft" } as const;
      return send({ verb: "claim", request: claim }, () => {});
    },
  };
};

const sendsTheReceiptWithItsNextHold: Change = ({ name: { role, project }, send }) => ({
  send: (request, answer) =>
    send(request, (given) => {
      answer(given);
      if (given.result !== "held" || request.verb !== "claim") return;
      if (request.request.mode !== "hard") return;
      const { holder_epoch } = given;
      const receipt = { role, project, holder_epoch, copy: "m1", seq: 1n };
      send({ verb: "receipt", request: receipt }, () => {});
    }),
});

const saysSilentWithEachDenial: Change = ({ clock, host, name, send }) => ({
  send: (request, answer) =>
    send(request, (given) => {
      answer(given);
      if (request.verb !== "read" || given.result !== "not_allowed") return;
      host.tell(name, { kind: "silent", since: clock.now() });
    }),
});

const releasesBesideItsReceipt =
  (nth: number): Change =>
  ({ name: { role, project }, send }) => {
    let receipts = 0;
    return {
      send: (request, answer) => {
        if (request.verb !== "receipt") return send(request, answer);
        receipts += 1;
        const drop = send(request, answer);
        const { holder_epoch } = request.request;
        const release = { role, project, holder_epoch, mode: "release" } as const;
        if (receipts === nth) send({ verb: "release", request: release }, () => {});
        return drop;
      },
    };
  };

const takesItsClaimsForRefused: Change = ({ send }) => ({
  send: (request, answer) => {
    if (request.verb !== "claim") return send(request, answer);
    send(request, () => {});
    answer({ result: "refused", reason: "held_by_other", holder: ANOTHER });
    return () => {};
  },
});

const claimsNoMoreAfterAnOldHeld: Change = ({ send }) => {
  const over = new Set<bigint>();
  let held: bigint | undefined;
  let isOver = false;
  return {
    send: (request, answer) => {
      if (isOver && request.verb === "claim") return () => {};
      return send(request, (given) => {
        const isLost = given.result === "superseded" || given.result === "refused";
        if (isLost && held !== undefined) over.add(held);
        if (given.result === "held") {
          held = given.holder_epoch;
          isOver ||= over.has(held);
        }
        answer(given);
      });
    },
  };
};

const namesNobodyAtARefusal: Change = ({ host, send }) => ({
  send: (request, answer) =>
    send(request, (given) => {
      answer(given);
      if (given.result === "refused") host.tell(request.request, { kind: "lost" });
    }),
});

const claimsNoMoreAfterAHandBack: Change = ({ send }) => {
  let isOver = false;
  return {
    send: (request, answer) => {
      if (isOver && request.verb === "claim") return () => {};
      return send(request, (given) => {
        const isRefused = given.result === "refused" && given.reason === "held_by_other";
        isOver ||= isRefused && given.holder?.handed_back === true;
        answer(given);
      });
    },
  };
};

const tells =
  (change: RoleNotice, when: RoleNotice["kind"]): Change =>
  ({ host }) => ({
    host: {
      give: (item) => host.give(item),
      tell: (role, notice) => host.tell(role, notice.kind === when ? change : notice),
      tellSession: (notice) => host.tellSession(notice),
    },
  });

const keepsQuiet =
  (kind: RoleNotice["kind"], after = 0): Change =>
  ({ host }) => {
    let told = 0;
    return {
      host: {
        give: (item) => host.give(item),
        tell: (role, notice) => {
          if (notice.kind === kind) told += 1;
          if (notice.kind !== kind || told <= after) host.tell(role, notice);
        },
        tellSession: (notice) => host.tellSession(notice),
      },
    };
  };

const tellsAlso =
  (when: RoleNotice["kind"], also: RoleNotice): Change =>
  ({ host }) => ({
    host: {
      give: (item) => host.give(item),
      tell: (role, notice) => {
        host.tell(role, notice);
        if (notice.kind === when) host.tell(role, also);
      },
      tellSession: (notice) => host.tellSession(notice),
    },
  });

const tellsAfter =
  (verb: RoleRequest["verb"], notice: RoleNotice): Change =>
  ({ host, send }) => ({
    send: (request, answer) =>
      send(request, (given) => {
        answer(given);
        if (request.verb === verb) host.tell(request.request, notice);
      }),
  });

const tellsEachHolder: Change = ({ host, send }) => {
  let named: string | undefined;
  return {
    send: (request, answer) =>
      send(request, (given) => {
        answer(given);
        const holder = given.result === "lease" ? given.holder?.session : undefined;
        if (holder === undefined || holder === ME.session || holder === named) return;
        if (named !== undefined) host.tell(request.request, { kind: "lost", holder });
        named = holder;
      }),
  };
};

const tellsNoHoldAfterALoss: Change = ({ host }) => {
  let isLost = false;
  return {
    host: {
      give: (item) => host.give(item),
      tell: (role, notice) => {
        isLost ||= notice.kind === "lost";
        if (!isLost || notice.kind !== "held") host.tell(role, notice);
      },
      tellSession: (notice) => host.tellSession(notice),
    },
  };
};

const tellsWithTheNextAnswer =
  (kind: RoleNotice["kind"]): Change =>
  ({ host, send }) => {
    let owed: (() => void) | undefined;
    return {
      host: {
        give: (item) => host.give(item),
        tell: (role, notice) => {
          if (notice.kind === kind) owed = () => host.tell(role, notice);
          else host.tell(role, notice);
        },
        tellSession: (notice) => host.tellSession(notice),
      },
      send: (request, answer) =>
        send(request, (given) => {
          owed?.();
          owed = undefined;
          answer(given);
        }),
    };
  };

const believesItsWish: Change = (options) => ({
  ...hears((answer) =>
    answer.result === "held"
      ? { result: "refused", reason: "held_by_other", holder: EARLIER_PROCESS }
      : answer
  )(options),
  ...tells({ kind: "held" }, "pending")(options),
});

const tellsFirst =
  (isTold: boolean): Change =>
  ({ host }) => ({
    host: {
      give: (item) => host.give(item),
      tell: (role, notice) => {
        const isNamed = notice.kind === "lost" && notice.holder !== undefined;
        if (isNamed) host.tell(role, { kind: "lost" });
        if (isTold || !isNamed) host.tell(role, notice);
      },
      tellSession: (notice) => host.tellSession(notice),
    },
  });

const EARLIER_PROCESS: RoleLeaseHolder = {
  session: ME.session,
  client_instance_id: "p0",
  holder_state: "live",
  last_seen: 0,
  handed_back: false,
};
const OWN_REFUSALS: Order = [
  "want",
  ...Array.from({ length: 8 }, (): Order => ["claim refused in its own name", "time"]).flat(),
];
const HANDED_BACK_BY_ANOTHER: Order = ["other takes", "other hands back", "want", "claim served"];

const namesTheHolderBefore = (): Change => {
  let before: RoleLeaseHolder | undefined;
  return hears((answer) => {
    if (answer.result === "lease" && answer.holder !== null) before = answer.holder;
    const isRefusal = answer.result === "refused" && answer.reason === "held_by_other";
    return isRefusal && before !== undefined ? { ...answer, holder: before } : answer;
  });
};

const looksTwice: Change = ({ send }) => ({
  send: (request, answer) => {
    if (request.verb !== "read") return send(request, answer);
    return send(request, (given) => {
      answer(given);
      send(request, () => {});
    });
  },
});

const claimsAgainAfterARefusal: Change = ({ send }) => ({
  send: (request, answer) =>
    send(request, (given) => {
      answer(given);
      if (request.verb === "claim" && given.result === "refused") send(request, () => {});
    }),
});

const claimsMoreAfterNoLease: Change = ({ send }) => {
  let refused: RoleRequest | undefined;
  return {
    send: (request, answer) =>
      send(request, (given) => {
        answer(given);
        const claim = refused;
        if (request.verb === "claim") refused = given.result === "refused" ? request : undefined;
        if (request.verb !== "read" || given.result !== "no_lease" || claim === undefined) return;
        refused = undefined;
        send(claim, () => {});
      }),
  };
};

const misses =
  (isMissed: (request: RoleRequest, nth: number) => boolean): Change =>
  ({ send }) => {
    const sent = new Map<string, number>();
    return {
      send: (request, answer) => {
        const nth = (sent.get(request.verb) ?? 0) + 1;
        sent.set(request.verb, nth);
        return send(request, isMissed(request, nth) ? () => {} : answer);
      },
    };
  };

export const RIGHT_AS_WELL: Readonly<Record<string, Omit<BrokenClient, "fault">>> = {
  "waits 10 seconds in place of 5 for a claim without an answer": {
    breaks: misses(({ verb }, nth) => verb === "claim" && nth === 3),
    order: TEN_SECONDS,
  },
};

export const BROKEN_CLIENTS: Readonly<Record<string, BrokenClient>> = {
  "leaves a lease that a restore has brought back as it is, also once its rights are back": {
    breaks: swallows(
      ({ verb }, nth) => (verb === "claim" && nth > 2) || (verb === "release" && nth > 1)
    ),
    order: [
      ...HELD,
      "rights go",
      "claim served",
      "a quarter of an hour",
      "an old lease comes back",
      "rights come",
    ],
    fault: "the session holds the role, and the host has heard not-allowed",
  },
  "claims by force after a look that gave no epoch": {
    breaks: claims((claim) => ({ ...claim, mode: "hard" })),
    order: ["take blind", "read served"],
    fault: "a claim by force without an epoch goes, and no refusal without a name asks for it",
  },
  "claims by force without an epoch after a refusal in another session's name": {
    breaks: hears((answer) =>
      answer.result === "refused" && answer.reason === "held_by_other"
        ? { result: "refused", reason: "held_by_other" }
        : answer
    ),
    order: ["take blind", "read served", "other takes", "claim served"],
    fault: "a claim by force without an epoch goes, and no refusal without a name asks for it",
  },
  "sends a claim by force without an epoch twice": {
    breaks: ({ send }) => ({
      send: (request, answer) => {
        if (isWithoutEpoch(request)) send(request, answer);
        return send(request, answer);
      },
    }),
    order: REFUSED_WITHOUT_A_NAME,
    fault: "a claim by force without an epoch goes, and no refusal without a name asks for it",
  },
  "keeps a claim by force back after a refusal without a name": {
    breaks: swallows(isWithoutEpoch),
    order: REFUSED_WITHOUT_A_NAME,
    fault: "a refusal has no name, and no claim by force goes at once",
  },
  "ends its wish by force at a refusal without a name": {
    breaks: tellsAfter("claim", { kind: "lost" }),
    order: REFUSED_WITHOUT_A_NAME,
    fault: "the host hears lost, and its wish is still open",
  },
  "claims softly after a claim by force without an epoch that has no answer": {
    breaks: claimsSoftlyInPlaceOfItsNextLook,
    order: [...REFUSED_WITHOUT_A_NAME, "claim lost", "time"],
    fault: "a soft claim follows one by force without an epoch, and no look has an answer",
  },
  "keeps its claim back after its look": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 2),
    order: [...REFUSED_WITHOUT_A_NAME, "claim lost", "other releases", "time", "read served"],
    fault: "a look finds nobody, and no claim goes at once",
  },
  "never looks before a claim by force": {
    breaks: swallows(({ verb }) => verb === "read"),
    order: ["take blind"],
    fault: "the host's wish waits, and no call goes for it",
  },
  "keeps a lease that a restore has brought back": {
    breaks: swallows(({ verb }) => verb === "release"),
    order: [...PASSED_ON, "an old lease comes back", "beat", "read served"],
    fault: "an epoch that is over is still this session's, and no release goes for it",
  },
  "sends such a release once, though it has no answer": {
    breaks: swallows(({ verb }, nth) => verb === "release" && nth > 1),
    order: [
      ...PASSED_ON,
      "an old lease comes back",
      "beat",
      "read served",
      "release lost",
      "time",
      "a second",
      "ask",
      "time",
      "read served",
    ],
    fault: "an epoch that is over is still this session's, and no release goes for it",
  },
  "releases such a lease once more after the answer": {
    breaks: ({ send }) => ({
      send: (request, answer) =>
        send(request, (given) => {
          if (request.verb === "release") send(request, () => {});
          answer(given);
        }),
    }),
    order: [...PASSED_ON, "an old lease comes back", "beat", "read served", "release served"],
    fault: "a call goes out under an epoch that is over",
  },
  "names the holder that its last look has named": {
    breaks: namesTheHolderBefore(),
    order: [...PASSED_ON, "want", "other takes", "claim served"],
    fault: "the host hears of another holder than the one that the library knows",
  },
  "takes another process of its session for another session": {
    breaks: tells({ kind: "lost", holder: ME.session }, "pending"),
    order: ["earlier process holds", "want", "claim served"],
    fault: "the host hears lost for a role that its own session is known to have",
  },
  "takes another session for a process of its own": {
    breaks: tells({ kind: "pending" }, "lost"),
    order: ["other takes", "want", "claim served"],
    fault: "the host hears pending, and no process of its session is known to have the role",
  },
  "takes a slow grant for a new hold": {
    breaks: hears((answer) =>
      answer.result === "held" ? { ...answer, holder_epoch: answer.holder_epoch + 9n } : answer
    ),
    order: ["want", "claim arrives", "other takes", "ask", "time", "read served", "claim served"],
    fault: "the host hears held for a role that the library does not know as its own",
  },
  "claims at once after a superseded": {
    breaks: hears((answer) =>
      answer.result === "superseded" ? { result: "claim_again" } : answer
    ),
    order: [
      ...HELD,
      "handled",
      "want",
      "claim arrives",
      "other takes",
      "receipt served",
      "claim served",
    ],
    fault: "a claim goes before the library has asked who took the role",
  },
  "gives a wish up whose slow grant is over, though nobody has the role": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 1),
    order: [
      "want",
      "claim arrives",
      "other takes",
      "other releases",
      "ask",
      "time",
      "read served",
      "claim served",
    ],
    fault: "the host's wish is still open, and nothing goes for it",
  },
  "passes over a look that names an older lease beside its hold": {
    breaks: hears((answer, request) =>
      request.verb === "read" && answer.result === "lease" && answer.holder !== null
        ? { ...answer, holder: HOLDS_IT, holder_epoch: answer.holder_epoch + 1n }
        : answer
    ),
    order: [...AFTER_ANOTHER, "the lease before comes back", "beat", "read served"],
    fault: "a look names an older lease beside the hold, and no claim goes",
  },
  "leaves out the epoch that its look has named": {
    breaks: claims(({ if_epoch: _, ...claim }) => claim),
    order: HANDED_BACK,
    fault: "a claim by force goes without the epoch that its look has named",
  },
  "names another epoch than its look": {
    breaks: claims((claim) =>
      claim.if_epoch === undefined ? claim : { ...claim, if_epoch: claim.if_epoch + 9n }
    ),
    order: HANDED_BACK,
    fault: "a claim by force names an epoch that neither the host nor its look has named",
  },
  "claims softly where its look has named an epoch": {
    breaks: claims(({ if_epoch: _, ...claim }) => ({ ...claim, mode: "soft" })),
    order: HANDED_BACK,
    fault: "a soft claim goes for a claim by force that has an epoch to name",
  },
  "claims again beside its hold after a refusal in its own name": {
    breaks: hears((answer) =>
      answer.result === "refused" ? { result: "unavailable", retry_after_ms: 1_000 } : answer
    ),
    order: [
      ...HELD,
      "pages are slow",
      "rights go",
      "rights come",
      "claim refused in its own name",
      "time",
    ],
    fault: "a claim follows a refusal in its own name beside a hold, and nothing asks for it",
  },
  "tells the end of a wish without the name of the holder": {
    breaks: tellsFirst(false),
    order: ["other takes", "want", "claim served"],
    fault: "a wish ends with another session, and the host does not hear its name",
  },
  "tells the name of the holder after a lost without one": {
    breaks: tellsFirst(true),
    order: PASSED_ON,
    fault: "the host hears a name after a lost without one, and that ends no wish",
  },
  "claims while an old release has to wait": {
    breaks: hears((answer, { verb }) =>
      verb === "release" && answer.result === "unavailable" ? { result: "done" } : answer
    ),
    order: [...WANTED_AGAIN, "release told to wait", "time"],
    fault: "a claim goes while the release of an epoch that is over still has to go",
  },
  "claims no more after an old release": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 2),
    order: [...WANTED_AGAIN, "release told to wait long and carried out", "beat", "read served"],
    fault: "the release of an epoch that is over no longer has to go, and no claim goes",
  },
  "looks no more after the 12 minutes though an old release has to wait": {
    breaks: swallows(({ verb }, nth) => verb === "read" && nth > 9),
    order: [
      ...HELD,
      "handled",
      "receipt served",
      ...WANTED_AGAIN.slice(HELD.length),
      "release told to wait long",
    ],
    fault: "no look goes with the heartbeat",
  },
  "never releases a role that the host has let go": {
    breaks: swallows(({ verb }) => verb === "release"),
    order: [...HELD, "handled", "receipt served", "release"],
    fault: "a role that the host gave up is still held",
  },
  "releases a lease only once that two restores have brought back": {
    breaks: swallows(({ verb }, nth) => verb === "release" && nth > 2),
    order: [...HELD, "handled", "receipt served", "release", "release served", ...FOUND_AGAIN],
    fault: "a role that the host gave up is still held",
  },
  "releases such a lease only once after another session had the role": {
    breaks: swallows(({ verb }, nth) => verb === "release" && nth > 1),
    order: [...PASSED_ON, "other releases", ...FOUND_AGAIN],
    fault: "the session holds the role, and the host has heard lost",
  },
  "claims no more once the role is pending": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 1),
    order: ["earlier process holds", "want", "claim served"],
    fault: "the first claim of a pending role waits too long",
  },
  "looks no more at a role that the host has given up": {
    breaks: swallows(({ verb }, nth) => verb === "read" && nth > 10),
    order: [
      ...HELD,
      "handled",
      "receipt served",
      "a quarter of an hour",
      "release",
      "release arrives",
      "an old lease comes back",
      "time",
      "a second",
      "ask",
      "time",
      "read served",
      "release served",
    ],
    fault: "a role that the host gave up is still held",
  },
  "tells the host each holder of a role that it has given up": {
    breaks: tellsEachHolder,
    order: [...PASSED_ON, "a quarter of an hour", "other takes"],
    fault: "the host hears of another holder than the one that the library knows",
  },
  "looks for twice the 12 minutes": {
    breaks: ({ clock }) => {
      const from = clock.now();
      const now = () => from + (clock.now() - from) / 2;
      return { clock: { now, setTimer: clock.setTimer } };
    },
    order: [...HELD, "handled", "receipt served", "release", "release served"],
    fault: "the looks go on after one that went out after the 12 minutes is answered",
  },
  "sends no claim with the heartbeat after new rights": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 3),
    order: [
      ...HELD,
      "handled",
      "receipt served",
      "rights go",
      "claim lost",
      "rights come",
      "claim served",
      "beat",
    ],
    fault: "no claim goes with the heartbeat after new rights",
  },
  "says nothing of another session that has the role": {
    breaks: keepsQuiet("lost"),
    order: [...HELD, "other takes"],
    fault: "another session has the role, and the host last heard held",
  },
  "says nothing of another process that has the role": {
    breaks: keepsQuiet("pending"),
    order: ["earlier process holds", "want", "claim served"],
    fault: "another process of the session has the role, and the host last heard nothing",
  },
  "gives a role up after the leases are lost": {
    breaks: hears((answer) =>
      answer.result === "claim_again" ? { result: "superseded" } : answer
    ),
    order: ["other takes", "want", "other releases", "claim served", "leases are lost", "push"],
    fault: "nobody came between, and the session has no role",
  },
  "refuses to hear that its claim by force has been refused": {
    breaks: hears((answer, { verb }) =>
      verb === "claim" && answer.result === "refused"
        ? { result: "unavailable", retry_after_ms: 1_000 }
        : answer
    ),
    order: ["other takes", "take", "other takes", "claim served"],
    fault: "a claim by force goes for a wish that has ended",
  },
  "claims by force after a refusal for its rights": {
    breaks: hears((answer, { verb }) =>
      verb === "claim" && answer.result === "refused"
        ? { result: "unavailable", retry_after_ms: 1_000 }
        : answer
    ),
    order: ["other takes", "rights go", "take", "claim served"],
    fault: "a claim by force goes for a wish that has ended",
  },
  "waits with its look though the epoch has ended": {
    breaks: swallows(({ verb }, nth) => verb === "read" && nth > 1),
    order: [
      ...HELD,
      "handled",
      "take blind",
      "read arrives",
      "leases are lost",
      "receipt served",
      "read served",
    ],
    fault: "a look waits, though the library has learned something since the last one",
  },
  "says only with the next answer that a role moves again": {
    breaks: tellsWithTheNextAnswer("answers"),
    order: [
      ...HELD,
      "handled",
      "receipt served",
      "connection breaks",
      "time",
      "release",
      "a second",
    ],
    fault: "the host hears later that a role moves again, which it no longer awaits",
  },
  "says at once that a role moves again that stands still": {
    breaks: tellsAlso("silent", { kind: "answers" }),
    order: OWN_REFUSALS,
    fault: "the host hears that its role moves again, and nothing has moved",
  },
  "says nothing of a role that stands still": {
    breaks: keepsQuiet("silent"),
    order: OWN_REFUSALS,
    fault: "a role stands still for more than two minutes, and the host does not hear it",
  },
  "believes in its hold after a refusal for its rights": {
    breaks: tellsAlso("not-allowed", { kind: "held" }),
    order: [...HELD, "rights go", "claim served"],
    fault: "after a not_allowed the host hears held before an answer allows it",
  },
  "tells a loss that nobody has caused": {
    breaks: tellsAlso("held", { kind: "lost" }),
    order: HELD,
    fault: "a wish ends with lost, and nobody else has had the role since",
  },
  "reads the mail of a role before the host knows that it is held": {
    breaks: keepsQuiet("held"),
    order: HELD,
    fault: "a page is read, and the host does not know the role as held",
  },
  "asks nothing after a superseded": {
    breaks: swallows(({ verb }) => verb === "read"),
    order: [...HELD, "handled", "other takes", "receipt served"],
    fault: "after a superseded nothing asks at once who has the role",
  },
  "asks only once after a superseded": {
    breaks: swallows(({ verb }, nth) => verb === "read" && nth > 1),
    order: [...HELD, "handled", "other takes", "receipt served", "read lost"],
    fault: "the look after a superseded has no answer, and does not go again",
  },
  "tells a loss while its wish is open": {
    breaks: tellsAfter("claim", { kind: "lost" }),
    order: HANDED_BACK_BY_ANOTHER,
    fault: "the host hears lost, and its wish is still open",
  },
  "tells a loss while its claim is on its way": {
    breaks: tellsAfter("read", { kind: "lost" }),
    order: [...HELD, "ask", "want", "other takes", "other releases", "read served"],
    fault: "the host hears lost, and its open claim still has to say who has the role",
  },
  "says nothing of a hold that is over while its claim has to wait": {
    breaks: keepsQuiet("lost"),
    order: [
      ...HELD,
      "want",
      "claim told to wait",
      "other takes",
      "other releases",
      "beat",
      "read served",
    ],
    fault: "a hold is over, the claim waits for a named time, and the host hears nothing",
  },
  "says nothing of another process while its claim has to wait": {
    breaks: keepsQuiet("pending"),
    order: ["want", "claim told to wait long", "earlier process holds", "beat", "read served"],
    fault: "the claim waits, another process has the role, and the host does not hear it",
  },
  "takes a look at an earlier process of its session for the proof of its rights": {
    breaks: tellsAfter("read", { kind: "pending" }),
    order: [
      "earlier process holds",
      "want",
      "rights go",
      "claim served",
      "rights come",
      "claim told to wait",
      "beat",
      "read served",
    ],
    fault: "after a not_allowed the host hears pending before an answer allows it",
  },
  "says nothing of the hold that its claim has won after a slow look at another session": {
    breaks: tellsNoHoldAfterALoss,
    order: [
      ...HELD,
      "other takes",
      "want",
      "time",
      "a second",
      "claim told to wait long",
      "push",
      "a second",
      "a second",
      "a second",
      "a second",
      "read served",
      "other releases",
      "claim answer lost",
    ],
    fault: "a wish ends with the session's own hold, and the host does not hear held",
  },
  "says nothing of another session while its claim has to wait": {
    breaks: keepsQuiet("lost"),
    order: ["want", "claim told to wait long", "other takes", "beat", "read served"],
    fault: "an answer names another holder, and the host does not hear that name",
  },
  "ends its wish by a look from before its claim was told to wait": {
    breaks: tellsAfter("read", { kind: "lost", holder: ANOTHER.session }),
    order: [
      "other takes",
      "want",
      "claim told to wait",
      "ask",
      ...Array<OrderEvent>(5).fill("time"),
      "claim told to wait",
      "read served",
    ],
    fault: "the host hears lost, and its wish is still open",
  },
  "ends its wish by a look while a claim of the connection before is on its way": {
    breaks: tellsAfter("read", { kind: "lost", holder: ANOTHER.session }),
    order: ["other takes", "want", "connection", "claim told to wait", "ask", "read served"],
    fault: "the host hears lost, and its wish is still open",
  },
  "ends its wish by a look while a claim of the word before is on its way": {
    breaks: tellsAfter("read", { kind: "lost", holder: ANOTHER.session }),
    order: [
      "other takes",
      "want",
      "want",
      "connection",
      "claim told to wait",
      "ask",
      "read served",
    ],
    fault: "the host hears lost, and its wish is still open",
  },
  "ends its wish by a refusal while an older claim is on its way": {
    breaks: tellsAfter("claim", { kind: "lost", holder: ANOTHER.session }),
    order: ["other takes", "want", "connection", "claim served"],
    fault: "the host hears lost, and its wish is still open",
  },
  "ends its next wish by the newest refusal while the claim of a second before has no answer": {
    breaks: tellsAfter("claim", { kind: "lost", holder: ANOTHER.session }),
    order: [
      "other takes",
      "want",
      "claim served",
      "want",
      "a second",
      "connection",
      "claim served",
    ],
    fault: "the host hears lost, and its wish is still open",
  },
  "ends its wish by a refusal without a name while an older claim is on its way": {
    breaks: tellsAfter("claim", { kind: "lost" }),
    order: ["other takes", "want", "connection", "claim refused without a name"],
    fault: "the host hears lost, and its wish is still open",
  },
  "ends its wish by a look while its claim by force without an epoch is on its way": {
    breaks: tellsAfter("read", { kind: "lost", holder: ANOTHER.session }),
    order: [...REFUSED_WITHOUT_A_NAME, "other takes", "connection", "read served"],
    fault: "the host hears lost, and its wish is still open",
  },
  "ends its wish by a look while its claim by force with an epoch is on its way": {
    breaks: tellsAfter("read", { kind: "lost", holder: ANOTHER.session }),
    order: [
      "other takes",
      "take",
      "other releases",
      "other takes",
      "connection",
      "claim told to wait",
      "ask",
      "read served",
    ],
    fault: "the host hears lost, and its wish is still open",
  },
  "claims after a lost where a look without a lease settles the claim before by its age": {
    breaks: claimsMoreAfterNoLease,
    order: SETTLED_BY_AGE,
    fault: "a claim goes for a role that the host knows as lost",
  },
  "says lost for a refusal that a claim without an answer holds back, once a look finds no lease": {
    breaks: tellsAfter("read", { kind: "lost" }),
    order: HELD_BACK,
    fault: "a look is told that is older than what the library knows of the holder",
  },
  "sends nothing after a refusal that a claim without an answer holds back, once a look finds no lease":
    {
      breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 2),
      order: HELD_BACK,
      fault: "the host's wish is still open, and nothing goes for it",
    },
  "says nothing where the claim after such a look goes again and its repeat is refused": {
    breaks: keepsQuiet("lost"),
    order: [
      ...HELD_BACK,
      "claim served",
      "read served",
      "time",
      "ask",
      "time",
      "read served",
      "claim served",
      "claim served",
    ],
    fault: "another session has the role, and the host last heard nothing",
  },
  "claims no more for a host that asks again after such a look": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 3),
    order: [...SETTLED_BY_AGE, "claim served", "read served", "want"],
    fault: "the host's wish waits, and no call goes for it",
  },
  "claims no more where the look after the 5 seconds says that the role is handed back": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 3),
    order: [
      ...HELD,
      "leases are lost",
      "ask",
      "read served",
      "want",
      "other takes",
      "connection",
      "ask",
      "time",
      "claim served",
      "other hands back",
      "read served",
    ],
    fault: "the host wants a role that the session does not hold, and no claim has a time",
  },
  "asks nobody once the 5 seconds of a claim without an answer are over": {
    breaks: swallows(({ verb }) => verb === "read"),
    order: ["other takes", "want", "connection", "claim served"],
    fault: "the 5 seconds of a claim without an answer are over, and nothing asks who has the role",
  },
  "asks nobody again once the look after the 5 seconds of a claim was told to wait": {
    breaks: swallows(({ verb }, nth) => verb === "read" && nth > 1),
    order: ["other takes", "want", "connection", "claim served", "time", "read told to wait"],
    fault: "the host wants a role that the session does not hold, and no claim has a time",
  },
  "says nothing of another session that a look names after the 5 seconds of its claim": {
    breaks: keepsQuiet("lost"),
    order: ["other takes", "want", "connection", "claim served", "time", "read served"],
    fault: "a wish ends with another session, and the host does not hear its name",
  },
  "says nothing of the next session that a look names, once the 5 seconds of its claim are over": {
    breaks: keepsQuiet("lost", 1),
    order: [
      ...HELD,
      "want",
      "connection",
      "other takes",
      "claim told to wait long",
      "ask",
      "read served",
      "other takes",
      "time",
      "read served",
    ],
    fault: "a look names another holder than the last lost, and the host is not told",
  },
  "says nothing of another session that a look names five seconds after its claim": {
    breaks: keepsQuiet("lost"),
    order: ["other takes", "want", "ask", "time", "claim told to wait long", "read served"],
    fault: "an answer names another holder, and the host does not hear that name",
  },
  "claims no more after the 5 seconds of a claim, though the look names an epoch that is over": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 3),
    order: [
      ...PASSED_ON,
      "other takes",
      "want",
      "connection",
      "claim served",
      "an old lease comes back",
      "time",
      "read served",
    ],
    fault: "the host wants a role that the session does not hold, and no claim has a time",
  },
  "claims again after the refusal of a claim from the word before, and the host knows the role as lost":
    {
      breaks: claimsAgainAfterARefusal,
      order: [
        ...HELD,
        "connection",
        "release",
        "other takes",
        "take blind",
        "read served",
        "claim served",
      ],
      fault: "a claim goes for a role that the host knows as lost",
    },
  "tells a hold that it does not believe in itself": {
    breaks: believesItsWish,
    order: HELD,
    fault: "the host has heard held, and the mail of the role stands",
  },
  "claims once for a role that another session has handed back": {
    breaks: swallows(({ verb }, nth) => verb === "claim" && nth > 1),
    order: HANDED_BACK_BY_ANOTHER,
    fault: "the host wants a role that the session does not hold, and no claim has a time",
  },
  "releases nothing once the role is not allowed": {
    breaks: swallows(({ verb }) => verb === "release"),
    order: [...HELD, "handled", "receipt served", "rights go", "claim served"],
    fault: "a role that the host may not have is still held, and no release goes for it",
  },
  "claims no more after a late held, though its wish is open": {
    breaks: claimsNoMoreAfterAnOldHeld,
    order: [
      ...HELD,
      "want",
      "time",
      "claim newest arrives",
      "other takes",
      "other hands back",
      "push",
      "read served",
    ],
    fault: "the host hears lost, no other session keeps the role, and no claim goes",
  },
  "claims no more after the last refusal, though its holder has handed the role back": {
    breaks: claimsNoMoreAfterAHandBack,
    order: [...PASSED_ON, "want", "time", "other hands back"],
    fault: "the host hears lost, no other session keeps the role, and no claim goes",
  },
  "names nobody at once after the refusal of an earlier try, and claims no more": {
    breaks: (options) =>
      namesNobodyAtARefusal({ ...options, ...claimsNoMoreAfterAnOldHeld(options) }),
    order: [
      ...HELD,
      "want",
      "time",
      "claim newest arrives",
      "other takes",
      "other hands back",
      "claim served",
    ],
    fault: "the host hears lost, no other session keeps the role, and no claim goes",
  },
  "goes by an older look, though the last refusal says that the role is handed back": {
    breaks: claimsNoMoreAfterAHandBack,
    order: [...HELD, "want", "time", "other takes", "push", "read served", "other hands back"],
    fault: "the host hears lost, no other session keeps the role, and no claim goes",
  },
  "looks once more after each look": {
    breaks: looksTwice,
    order: [...PASSED_ON, "a quarter of an hour"],
    fault: "the same look goes again at once, and nothing has moved",
  },
  "looks twice for a claim that was told to wait while a look was out": {
    breaks: looksTwice,
    order: [
      ...HELD,
      "handled",
      "connection",
      "release",
      "other takes",
      "receipt served",
      "claim told to wait",
    ],
    fault: "the same look goes again at once, and nothing has moved",
  },
  "sends the receipt of a message under the next hold, though a refusal without a name came between":
    {
      breaks: sendsTheReceiptWithItsNextHold,
      order: [
        ...HELD,
        "hidden session holds",
        "take blind",
        "read served",
        "handled",
        "claim served",
        "claim served",
      ],
      fault: "a receipt goes for a message that is another holder's by now",
    },
  "says silent for a role that is denied, and that the host has not asked for again": {
    breaks: saysSilentWithEachDenial,
    order: [...HELD, "rights go", "claim served", "a quarter of an hour"],
    fault: "the host hears silent for a role that its rights do not reach",
  },
  "sends no slow look though no other read is out": {
    breaks: swallows(({ verb }, nth) => verb === "read" && nth > 10),
    order: [
      ...HELD,
      "rights go",
      "claim served",
      "a quarter of an hour",
      "take blind",
      "read served",
      "handled",
      "a slow look",
    ],
    fault: "no look goes with the heartbeat",
  },
  "releases a role five seconds after the host's word, and a receipt is owed": {
    breaks: releasesBesideItsReceipt(2),
    order: [...HELD, "handled", "release", "time"],
    fault: "the role is released before a handled message has its receipt",
  },
  "releases a role with the host's second word, no release has gone, and a receipt is owed": {
    breaks: releasesBesideItsReceipt(3),
    order: [...HELD, "handled", "release", "time", "release", "connection"],
    fault: "the role is released before a handled message has its receipt",
  },
  "releases a role with a release from before the host asked again, and a receipt is owed": {
    breaks: releasesBesideItsReceipt(3),
    order: [...HELD, "handled", "release", "time", "time", "want", "release", "connection"],
    fault: "the role is released before a handled message has its receipt",
  },
  "releases a role that the host let go beside its receipt on a new connection": {
    breaks: releasesBesideItsReceipt(3),
    order: [...HELD, "handled", "release", "time", "time", "connection"],
    fault: "a release goes out beside an open receipt of its epoch on a new connection",
  },
  "releases a role that the host wants again beside its receipt on a new connection": {
    breaks: releasesBesideItsReceipt(3),
    order: [...HELD, "handled", "release", "time", "time", "want", "connection"],
    fault: "a release goes out beside an open receipt of its epoch on a new connection",
  },
  "takes a claim for refused that can still win, and ends at once": {
    breaks: takesItsClaimsForRefused,
    order: ["want", "connection", "old claim arrives", "release", "ends"],
    fault: "the program ends though a claim of its own can still have the role",
  },
  "makes up what its looks say": {
    breaks: ({ send }) => ({
      send: (request, answer) => {
        if (request.verb !== "read") return send(request, answer);
        answer({ result: "no_lease" });
        return () => {};
      },
    }),
    order: ["want", "claim arrives", "claim answer lost", "release"],
    fault: "the session has the role, and nothing finds it any more",
  },
};

export function broken(library: OrderLibrary, breaks: Change): OrderLibrary {
  const { RoleActor } = library;
  return {
    ...library,
    RoleActor: class extends RoleActor {
      constructor(options: RoleActorOptions) {
        super({ ...options, ...breaks(options) });
      }
    },
  };
}
