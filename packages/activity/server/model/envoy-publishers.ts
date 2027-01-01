import facts from "./testdata/envoy-publisher-facts.json";

const maxSubjectBytes = 4032;
const shortTopicNamespaces = new Set([
  "github",
  "dispatch",
  "agent",
  "role",
  "team",
  "slack",
  "legion",
  "ghostwispr",
  "whatsapp",
  "envoy",
]);

export function wireFilter(raw: string): string {
  const namespace = raw.split(".", 1)[0];
  return namespace !== undefined && shortTopicNamespaces.has(namespace)
    ? `notifications.${raw}`
    : raw;
}

type SlotFact = {
  index: number;
  t: "lit" | "cap";
  v?: string;
  domain?: string;
  waived_by_anchor?: boolean;
  members?: readonly string[];
  min_tokens?: number;
  max_tokens?: number;
  variable_run?: boolean;
  followed_by_fixed_suffix?: number;
  finite_for?: Readonly<Record<string, readonly string[] | undefined>>;
  open_for?: readonly string[];
};
type PublisherFact = {
  key: string;
  origin: "local" | "retained-external" | "grammar-domain";
  slots: readonly SlotFact[];
  tail?: SlotFact;
  matcher: boolean;
  wrapper: boolean;
  exception_wrapper?: boolean;
  family_claim?: readonly string[];
  credit: boolean;
  pr?: "numbered" | "numberless";
  dispatch_issue: boolean;
  since?: string;
  event_allow?: readonly string[];
  event_supplemental?: Readonly<Record<string, string>>;
};
type SlotDomain = { minBytes: number; accepts: (token: string) => boolean };
type SubjectSlot = string | SlotDomain;
type Shape = {
  slots: readonly SubjectSlot[];
  repeat?: { index: number; minTokens: number; slot: SlotDomain; requiresExplicitToken?: boolean };
};
type Credit = { shape: Shape; since?: number };
type Publisher = {
  key: string;
  origin: PublisherFact["origin"];
  grammar: readonly Shape[];
  anchors: readonly Shape[];
  familyClaim?: readonly string[];
  credit: readonly Credit[];
  pr?: PublisherFact["pr"];
  dispatchIssue: boolean;
  exceptionWrapper: boolean;
};

function domain(pattern: RegExp, minBytes: number): SlotDomain {
  return { minBytes, accepts: (token) => pattern.test(token) };
}

const segment = domain(/^[^. \t\r\n*>]+$/, 1);
const domains: Record<string, SlotDomain | undefined> = {
  segment,
  sanitized_segment: segment,
  digits: domain(/^[0-9]+$/, 1),
  int32: {
    minBytes: 1,
    accepts: (token) => /^[1-9][0-9]{0,9}$/.test(token) && Number(token) <= 2_147_483_647,
  },
  signedInt64: {
    minBytes: 1,
    accepts: (token) => {
      if (!/^(?:0|-?[1-9][0-9]{0,18})$/.test(token)) return false;
      const value = BigInt(token);
      return value >= -9_223_372_036_854_775_808n && value <= 9_223_372_036_854_775_807n;
    },
  },
  streamNumber: domain(/^[1-9][0-9]{0,8}$/, 1),
  canonicalMinute: {
    minBytes: 1,
    accepts: (token) => /^[1-9][0-9]{0,2}$/.test(token) && Number(token) <= 180,
  },
  projectKey: domain(/^[A-Z][A-Z0-9]{1,9}$/, 2),
  envoyProject: domain(/^(?:_|[A-Z][A-Z0-9]{1,9})$/, 1),
  issueKey: domain(/^[A-Z][A-Z0-9]*-[0-9]+$/, 3),
  artifactSlug: domain(/^[a-z0-9]+(?:-[a-z0-9]+)*$/, 1),
  roleToken: domain(/^[a-z0-9][a-z0-9_-]*$/, 1),
  nativeSessionID: domain(/^[-/_=A-Za-z0-9]{1,1905}$/, 1),
  whatsappGroup: domain(/^[^. \t\r\n*>]+@g$/, 3),
};

function slotDomain(name: string | undefined): SlotDomain {
  const found = name === undefined ? undefined : domains[name];
  if (found === undefined) throw new Error(`Unknown Envoy publisher domain ${name}`);
  return found;
}

function literal(slot: SlotFact): string {
  if (slot.t !== "lit" || slot.v === undefined) throw new Error("Missing Envoy publisher literal");
  return slot.v;
}

function compileSlot(slot: SlotFact, anchor: boolean): SubjectSlot {
  if (slot.t === "lit") return literal(slot);
  if (anchor && slot.waived_by_anchor !== false) return segment;
  if (slot.domain === "closed_set" && slot.members !== undefined) {
    const members = new Set(slot.members);
    return {
      minBytes: Math.min(...slot.members.map((member) => Buffer.byteLength(member))),
      accepts: (token) => members.has(token),
    };
  }
  return slotDomain(slot.domain);
}

function compile(row: PublisherFact): Publisher {
  const variable = row.slots.find((slot) => slot.variable_run);
  const fixed = row.slots.filter((slot) => !slot.variable_run);
  const slots = fixed.map((slot) => compileSlot(slot, false));
  const tail = variable ?? row.tail;
  const anchor: Shape = {
    slots: fixed.map((slot) => compileSlot(slot, true)),
    repeat:
      tail === undefined
        ? undefined
        : {
            index: tail.index,
            minTokens: tail.min_tokens ?? 1,
            slot: segment,
          },
  };
  const since = row.since === undefined ? undefined : Date.parse(row.since);
  const eventShape = (event: string): Shape => ({ slots: [...slots, ...event.split(".")] });
  let grammar: Shape[];
  let credit: Credit[] | undefined;
  if (tail === undefined) {
    grammar = [{ slots }];
  } else if (tail.domain === "dispatch_event_vocabulary") {
    credit = [
      ...(row.event_allow ?? []).map((event) => ({ shape: eventShape(event), since })),
      ...Object.entries(row.event_supplemental ?? {}).map(([event, start]) => ({
        shape: eventShape(event),
        since: Date.parse(start),
      })),
    ];
    grammar = credit.map(({ shape }) => shape);
  } else if (tail.finite_for !== undefined) {
    const members = fixed.at(-1)?.members ?? [];
    const prefix = slots.slice(0, -1);
    grammar = members.flatMap((member) => {
      const events = tail.finite_for?.[member];
      const root = [...prefix, member];
      if (events !== undefined) return events.map((event) => ({ slots: [...root, event] }));
      return [
        { slots: tail.open_for?.includes(member) ? [...root, slotDomain(tail.domain)] : root },
      ];
    });
  } else if (tail.domain === "closed_set") {
    grammar = (tail.members ?? []).map(eventShape);
  } else if (tail.domain === "rolePath") {
    if (
      tail.min_tokens !== 1 ||
      tail.max_tokens !== 2 ||
      (variable !== undefined && slots.length - tail.index !== tail.followed_by_fixed_suffix)
    )
      throw new Error(`Invalid Envoy role path bounds for ${row.key}`);
    const prefix = slots.slice(0, tail.index);
    const suffix = slots.slice(tail.index);
    const role = slotDomain("roleToken");
    grammar = [
      { slots: [...prefix, role, ...suffix] },
      { slots: [...prefix, slotDomain("envoyProject"), role, ...suffix] },
    ];
  } else {
    grammar = [
      {
        slots,
        repeat: {
          index: tail.index,
          minTokens: tail.min_tokens ?? 1,
          slot: slotDomain(tail.domain),
        },
      },
    ];
  }
  const fixedTail =
    tail !== undefined &&
    tail.domain !== "rolePath" &&
    grammar.every((shape) => shape.repeat === undefined);
  const anchors: Shape[] = fixedTail
    ? [...new Set(grammar.map((shape) => shape.slots.length - slots.length))].map((length) => ({
        slots: [...anchor.slots, ...Array.from({ length }, () => segment)],
      }))
    : [anchor];
  const eventSlot = tail ?? fixed.at(-1);
  if (
    row.key.startsWith("notifications.dispatch.") &&
    (eventSlot?.domain === "dispatch_event_vocabulary" || eventSlot?.domain === "closed_set")
  ) {
    anchors.push({
      slots: slots.slice(0, eventSlot.index),
      repeat: { index: eventSlot.index, minTokens: 1, slot: segment, requiresExplicitToken: true },
    });
  }
  return {
    key: row.key,
    origin: row.origin,
    grammar,
    anchors,
    familyClaim: row.family_claim,
    credit: row.credit ? (credit ?? grammar.map((shape) => ({ shape, since }))) : [],
    pr: row.pr,
    dispatchIssue: row.dispatch_issue,
    exceptionWrapper: row.exception_wrapper !== false,
  };
}

function wrap(row: Publisher, prefix: readonly string[]): Publisher {
  const prefixShape = (shape: Shape): Shape => ({
    slots: [...prefix, ...shape.slots],
    repeat:
      shape.repeat === undefined
        ? undefined
        : {
            ...shape.repeat,
            index: shape.repeat.index + prefix.length,
          },
  });
  return {
    ...row,
    anchors: row.anchors.map(prefixShape),
    grammar: row.grammar.map(prefixShape),
    familyClaim: undefined,
    credit: row.credit.map(({ shape, since }) => ({ shape: prefixShape(shape), since })),
    pr: undefined,
    dispatchIssue: false,
  };
}

const rows = facts.rows as readonly PublisherFact[];
const unwrapped = rows.filter((row) => row.matcher && !row.wrapper).map(compile);
const claimed = unwrapped.filter((row) => row.familyClaim !== undefined);
const wrapper = rows.find((row) => row.wrapper && !row.matcher);
const wrapperPrefix = wrapper?.slots.map(literal);
const wrapped =
  wrapperPrefix === undefined
    ? []
    : unwrapped.filter((row) => row.exceptionWrapper).map((row) => wrap(row, wrapperPrefix));
const publishers = [...unwrapped, ...wrapped];

export function envoyPublisherCoverage() {
  const byOrigin = (origin: PublisherFact["origin"]) =>
    unwrapped
      .filter((row) => row.origin === origin && row.grammar.length > 0)
      .map((row) => row.key);
  const local = byOrigin("local");
  if (wrapper !== undefined && wrapped.some((row) => row.grammar.length > 0))
    local.push(wrapper.key);
  return {
    schema: 1,
    family_keys: local.sort(),
    retained_family_keys: byOrigin("retained-external").sort(),
    grammar_family_keys: byOrigin("grammar-domain").sort(),
    crediting_family_keys: unwrapped
      .filter((row) => row.credit.length > 0)
      .map((row) => row.key)
      .sort(),
  };
}

function intersects(tokens: readonly string[], { slots, repeat }: Shape): boolean {
  const trailing = tokens.at(-1) === ">";
  const prefixLength = tokens.length - Number(trailing);
  if (repeat?.requiresExplicitToken && prefixLength <= repeat.index) return false;
  const minLength = slots.length + (repeat?.minTokens ?? 0);
  const length = trailing ? Math.max(minLength, tokens.length) : tokens.length;
  if (length < minLength || (length > slots.length && repeat === undefined)) return false;
  const repeatLength = length - slots.length;
  let bytes = length - 1;
  for (let index = 0; index < length; index++) {
    const slot =
      repeat === undefined || index < repeat.index
        ? slots[index]
        : index < repeat.index + repeatLength
          ? repeat.slot
          : slots[index - repeatLength];
    const token = index < prefixLength ? tokens[index] : "*";
    if (slot === undefined || token === undefined) return false;
    if (token === "*") {
      bytes += typeof slot === "string" ? Buffer.byteLength(slot) : slot.minBytes;
    } else {
      if (typeof slot === "string" ? token !== slot : !slot.accepts(token)) return false;
      bytes += Buffer.byteLength(token);
    }
  }
  return bytes <= maxSubjectBytes;
}

export type EnvoyFilter = number | "absent" | "corrupt" | "dispatch" | "agent" | undefined;

// What a topic's tokens say against the publisher facts: whether the topic is corrupt, the start
// of each credit that each publisher's topics share with it, and whether a publisher's grammar or
// anchor takes it. It depends on the topic alone; a call's time, repository and packing only
// choose from it.
type TopicReading =
  | "corrupt"
  | {
      tokens: readonly string[];
      credited: readonly { row: Publisher; since: readonly (number | undefined)[] }[];
      grammar: boolean;
      anchor: boolean;
    };

function readTopic(raw: string): TopicReading {
  const wire = wireFilter(raw);
  const tokens = wire.split(".");
  if (
    /[ \t\r\n]/.test(wire) ||
    Buffer.byteLength(wire) > maxSubjectBytes ||
    tokens.includes("") ||
    tokens.slice(0, -1).includes(">")
  )
    return "corrupt";

  const claim = claimed.find((row) =>
    row.familyClaim?.every((token, index) => tokens[index] === token)
  );
  if (claim !== undefined && !claim.grammar.some((shape) => intersects(tokens, shape)))
    return "corrupt";

  return {
    tokens,
    credited: publishers.flatMap((row) => {
      const since = row.credit
        .filter(({ shape }) => intersects(tokens, shape))
        .map((credit) => credit.since);
      return since.length === 0 ? [] : [{ row, since }];
    }),
    grammar: publishers.some((row) => row.grammar.some((shape) => intersects(tokens, shape))),
    anchor: publishers.some((row) => row.anchors.some((shape) => intersects(tokens, shape))),
  };
}

// A time split asks for each subscription's topics again at each of its slices, so each topic's
// reading is kept, in a table that is emptied when it holds maxTopicReadings topics.
const maxTopicReadings = 4096;
const topicReadings = new Map<string, TopicReading>();

function topicReading(raw: string): TopicReading {
  const kept = topicReadings.get(raw);
  if (kept !== undefined) return kept;
  const reading = readTopic(raw);
  if (topicReadings.size >= maxTopicReadings) topicReadings.clear();
  topicReadings.set(raw, reading);
  return reading;
}

/** The number of topic readings kept now, at most maxTopicReadings. */
export function keptTopicReadings(): number {
  return topicReadings.size;
}

export function envoyFilter(
  raw: string,
  repository: string,
  at: number | undefined,
  packed = false
): EnvoyFilter {
  const reading = topicReading(raw);
  if (reading === "corrupt") return "corrupt";

  const matched = reading.credited
    .filter(({ since }) =>
      since.some((start) => start === undefined || (at !== undefined && start <= at))
    )
    .map(({ row }) => row);
  if (matched.length === 0) {
    if (reading.grammar) return undefined;
    return packed || reading.anchor ? "corrupt" : undefined;
  }
  if (matched.every((row) => row.dispatchIssue)) return "dispatch";
  if (matched.some((row) => row.pr === undefined)) return "agent";

  const [, , owner, name, , number] = reading.tokens;
  const exact = Number(number);
  const [assignedOwner, assignedName, extra] = repository.split("/");
  return owner !== undefined &&
    name !== undefined &&
    owner !== "*" &&
    name !== "*" &&
    !owner.includes("_") &&
    !name.includes("_") &&
    owner === assignedOwner &&
    name === assignedName &&
    extra === undefined &&
    number !== undefined &&
    /^[1-9][0-9]*$/.test(number) &&
    Number.isSafeInteger(exact) &&
    matched.every((row) => row.pr === "numbered")
    ? exact
    : "absent";
}
