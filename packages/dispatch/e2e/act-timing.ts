import type { Page } from "@playwright/test";

/** The preview CLI can inject `installActTiming` and call `judgeActTiming` too. Neither function
 * depends on Playwright. All timestamps use the document's performance time origin.
 * Each content target declares Element Timing, the approved frame mode, or held content.
 * Missing Element Timing never selects frame mode. No text clone or control remount is used.
 * An Element Timing token belongs to a target only when its element held that target's words as
 * the token was set, before its first paint. A later match never joins an earlier token. */
export interface ActPaint {
  readonly mode: "element" | "frame" | "held";
  readonly selector: string;
  readonly text: string;
  /** Every answer needed for this content, by full pathname and query. */
  readonly reads: readonly string[];
  /** Fixed before the act; only this member's actual ordered batch can activate the target. */
  readonly batch?: { readonly rule: string; readonly member: string };
  readonly id?: string;
  /** Opt-in proof for Details: exactly this selector's element, first inserted after the click.
   *  Other targets retain their established first-native-paint contract. */
  readonly elementProvenance?: "inserted-after-click";
}

export interface ActArm {
  readonly input: string;
  readonly scope: string;
  readonly reads: readonly string[];
  /** Parent answers explain a chain; the original input still starts every request's bound. */
  readonly chainedReads?: readonly { readonly path: string; readonly after: readonly string[] }[];
  readonly paints: readonly ActPaint[];
  /** Optional requests selected by the page's actual near band, never by a timing outcome. */
  readonly batches?: readonly ActBatchRule[];
  /** Successful answers already held before arm, with their original response provenance. */
  readonly heldReads?: readonly ActHeldRead[];
}

export interface ActBatchRule {
  readonly id: string;
  readonly pathname: string;
  readonly members: readonly string[];
}

export interface ActHeldRead {
  readonly path: string;
  readonly startTime: number;
  readonly responseEnd: number;
  readonly provenance: string;
}

export interface ActStartedRead {
  readonly path: string;
  readonly startTime: number;
}

export interface ActBatchBinding {
  readonly rule: string;
  readonly status: "not triggered" | "triggered";
  readonly paths: readonly string[];
  readonly occurrences: readonly {
    readonly path: string;
    readonly members: readonly string[];
    readonly startTime: number;
    readonly responseEnd: number;
  }[];
}

interface InputEntry {
  readonly name: string;
  readonly at: number;
}
interface EventEntry {
  readonly name: string;
  readonly startTime: number;
  readonly duration: number;
  readonly interactionId: number;
}
interface PaintEntry {
  readonly token: string;
  readonly renderTime: number;
  /** Native element identity joined only to its own registration, never a later selector match. */
  readonly element?: {
    readonly token: string;
    readonly registeredAt: number;
    readonly insertedAt: number | null;
    readonly insertedAfterClick: boolean;
    readonly textContent: string;
  };
}
interface ResourceEntry {
  readonly path: string;
  readonly startTime: number;
  readonly responseEnd: number;
}
export interface ActSnapshot {
  readonly supported: readonly string[];
  readonly armedAt: number;
  readonly input: readonly InputEntry[];
  readonly events: readonly EventEntry[];
  readonly resources: readonly ResourceEntry[];
  readonly startedReads?: readonly ActStartedRead[];
  readonly paints: readonly PaintEntry[];
  readonly frames: readonly { readonly target: number; readonly at: number }[];
  readonly required: ActArm;
  readonly content: readonly {
    readonly text: string;
    readonly present: boolean;
    readonly tokens: readonly string[];
  }[];
}
interface ActInstrument {
  arm(options: ActArm): void;
  read(): ActSnapshot;
  /** Resolves `true` once the record holds every declared target of the current arm drawn, by
   *  `judgeActTiming`'s rules, and `false` when `timeoutMs` passes first or a new arm begins. */
  painted(timeoutMs: number): Promise<boolean>;
}

declare global {
  interface Window {
    __dispatchActTiming?: ActInstrument;
  }
}

/** Self-contained page init script, run in the page with its own `window`, where Playwright
 * passes no argument. A unit test may pass an isolated DOM window with recording observers; the
 * argument stays `unknown` so the page-script type is not inferred from a whole window. An
 * unsupported observer is a hard failure. */
export function installActTiming(isolated?: unknown): void {
  const scope = (isolated ?? window) as Window & typeof globalThis;
  const { document, Element, HTMLElement, MutationObserver, PerformanceObserver, performance } =
    scope;
  const supported = PerformanceObserver.supportedEntryTypes;
  for (const type of ["event", "element", "resource"]) {
    if (!supported.includes(type)) throw new Error(`Act timing requires the ${type} observer`);
  }
  performance.setResourceTimingBufferSize(10_000);
  let arm: ActArm | undefined;
  let armedAt = 0;
  let serial = 0;
  let input: InputEntry[] = [];
  let events: EventEntry[] = [];
  let paints: PaintEntry[] = [];
  let resources: ResourceEntry[] = [];
  let startedReads: ActStartedRead[] = [];
  let frames: { target: number; at: number }[] = [];
  let frameHandle = 0;
  /** Each annotated element's arm and the targets whose words it held when annotated. */
  const tokens = new WeakMap<
    Element,
    {
      readonly serial: number;
      readonly targets: ReadonlySet<number>;
      readonly token: string;
      readonly registeredAt: number;
    }
  >();
  /** Per target, each candidate first seen without that target's words. */
  let unmatched: WeakSet<Element>[] = [];
  /** Per target, each token set while its element held that target's words. */
  let registered: string[][] = [];
  let clickedAt: number | undefined;
  // First connection is kept for the document's lifetime, including across arms and removals.
  // Mutation delivery is a birth fact only, never a paint timestamp.
  const births = new WeakMap<
    Element,
    { readonly at: number; readonly serial: number; readonly afterClick: boolean }
  >();
  const noteBirth = (element: Element) => {
    if (births.has(element)) return;
    births.set(element, {
      at: performance.now(),
      serial,
      afterClick: clickedAt !== undefined,
    });
  };
  for (const element of document.querySelectorAll("*")) noteBirth(element);
  const noteInsertions = (records: readonly MutationRecord[]) => {
    for (const record of records) {
      for (const node of record.addedNodes) {
        if (!(node instanceof Element)) continue;
        noteBirth(node);
        for (const element of node.querySelectorAll("*")) noteBirth(element);
      }
    }
  };
  /** Each pending `painted` wait of the current arm, ended once with its answer. */
  const waiters = new Set<(painted: boolean) => void>();
  // Taken before a later init script replaces the page's timers (installScheduledReadTracker),
  // so the instrument's own timeout is no timer of the page's.
  const setTimer = scope.setTimeout.bind(scope);
  const clearTimer = scope.clearTimeout.bind(scope);
  // Observe sends without holding an answer. This runs before the attribution wrapper, so a
  // still-pending conditional request is recorded even when Resource Timing has not emitted it.
  if (typeof scope.fetch === "function") {
    const fetch = scope.fetch.bind(scope);
    scope.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
      const raw = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      const method = init?.method ?? (input instanceof Request ? input.method : "GET");
      if (arm?.batches !== undefined && arm.batches.length > 0 && method.toUpperCase() === "GET") {
        const url = new URL(raw, scope.location.href);
        if (arm.batches.some((rule) => rule.pathname === url.pathname))
          startedReads.push({ path: `${url.pathname}${url.search}`, startTime: performance.now() });
      }
      return fetch(input, init);
    }) as typeof scope.fetch;
  }
  // Readiness is diagnostic; judgeActTiming validates ownership, unknown IDs and repetition.
  const readsFor = (paint: ActPaint): readonly string[] => {
    if (paint.batch === undefined) return paint.reads;
    const batch = paint.batch;
    const rule = arm?.batches?.find((rule) => rule.id === batch.rule);
    if (rule === undefined) return [];
    const paths = startedReads
      .filter((entry) => {
        const url = new URL(entry.path, "http://act.invalid");
        return (
          url.pathname === rule.pathname &&
          (url.searchParams.get("ids") ?? "").split(",").includes(batch.member)
        );
      })
      .map(({ path }) => path);
    return [...paint.reads, ...paths];
  };
  /** Whether the record already holds every declared target of `current` drawn, by the rules
   *  `judgeActTiming` reads it with: an element target holds a paint of one of its registered
   *  tokens at or after the latest of its answers, or after the act when it declares no read; a
   *  frame target holds its recorded frame; held content waits for nothing. It reads the record
   *  alone: no DOM, no layout. */
  const recordedDrawn = (current: ActArm): boolean => {
    const act = input[0]?.at;
    return current.paints.every((paint, target) => {
      const reads = readsFor(paint);
      if (paint.batch !== undefined && reads.length === 0) return true;
      if (paint.elementProvenance !== undefined && paint.mode !== "element") return false;
      if (paint.mode === "held") return true;
      if (paint.mode === "frame") return frames.some((frame) => frame.target === target);
      if (act === undefined) return false;
      const answers = reads.map(
        (path) =>
          resources.find((entry) => entry.path === path && entry.startTime >= act) ??
          current.heldReads?.find((entry) => entry.path === path)
      );
      if (answers.some((entry) => entry === undefined || entry.responseEnd === 0)) return false;
      const answer = Math.max(act, ...answers.map((entry) => entry?.responseEnd ?? 0));
      const own = registered[target] ?? [];
      return paints.some(
        (entry) =>
          own.includes(entry.token) &&
          entry.renderTime > 0 &&
          entry.renderTime >= answer &&
          (paint.elementProvenance === undefined ||
            (clickedAt !== undefined &&
              entry.element !== undefined &&
              entry.element.token === entry.token &&
              entry.element.insertedAfterClick &&
              entry.element.insertedAt !== null &&
              entry.element.insertedAt > clickedAt &&
              entry.element.insertedAt <= entry.element.registeredAt &&
              entry.element.registeredAt < entry.renderTime &&
              entry.renderTime > clickedAt &&
              entry.element.textContent.includes(paint.text)))
      );
    });
  };
  /** Ends every pending wait `true` once the record holds the arm drawn. */
  const answerWaiters = () => {
    if (waiters.size === 0 || arm === undefined || !recordedDrawn(arm)) return;
    for (const end of [...waiters]) end(true);
  };
  const observers: PerformanceObserver[] = [];
  const record = (type: string, consume: (entry: PerformanceEntry) => void) => {
    const observer = new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) consume(entry);
      // A paint or an answer can complete what a wait reads; an event entry cannot.
      if (type !== "event") answerWaiters();
    });
    observer.observe({
      type,
      buffered: true,
      ...(type === "event" ? { durationThreshold: 16 } : {}),
    });
    observers.push(observer);
    return { observer, consume };
  };
  const eventObserver = record("event", (entry) => {
    if (arm === undefined || entry.startTime < armedAt - 8) return;
    const event = entry as PerformanceEntry & { interactionId: number };
    events.push({
      name: event.name,
      startTime: event.startTime,
      duration: event.duration,
      interactionId: event.interactionId,
    });
  });
  const elementObserver = record("element", (entry) => {
    const paint = entry as PerformanceEntry & {
      identifier: string;
      renderTime: number;
      element?: Element | null;
    };
    if (arm === undefined || !paint.identifier.startsWith(`dispatch-act-${serial}-`)) return;
    const element = paint.element instanceof Element ? paint.element : undefined;
    const registration = element === undefined ? undefined : tokens.get(element);
    const birth = element === undefined ? undefined : births.get(element);
    // Text at delivery may reject this element, but can never register it for another target.
    paints.push({
      token: paint.identifier,
      renderTime: paint.renderTime,
      ...(element !== undefined &&
      registration?.serial === serial &&
      registration.token === paint.identifier
        ? {
            element: {
              token: registration.token,
              registeredAt: registration.registeredAt,
              insertedAt: birth?.at ?? null,
              insertedAfterClick: birth?.serial === serial && birth.afterClick,
              textContent: element.textContent ?? "",
            },
          }
        : {}),
    });
  });
  const resourceObserver = record("resource", (entry) => {
    if (arm === undefined || entry.startTime < armedAt) return;
    const resource = entry as PerformanceResourceTiming;
    const url = new URL(resource.name);
    resources.push({
      path: `${url.pathname}${url.search}`,
      startTime: resource.startTime,
      responseEnd: resource.responseEnd,
    });
  });
  const flush = () => {
    for (const { observer, consume } of [eventObserver, elementObserver, resourceObserver]) {
      for (const entry of observer.takeRecords()) consume(entry);
    }
    answerWaiters();
  };
  for (const name of [
    "pointerdown",
    "mousedown",
    "pointerup",
    "mouseup",
    "click",
    "keydown",
    "keyup",
  ]) {
    scope.addEventListener(
      name,
      (event) => {
        if (arm === undefined || !event.isTrusted || !(event.target instanceof Element)) return;
        if (event.target.closest(arm.input) === null) return;
        if (name === "click" && clickedAt === undefined) {
          // Drain prepress insertions before the capture listener hands control to React.
          noteInsertions(mutations.takeRecords());
          clickedAt = event.timeStamp;
        }
        input.push({ name, at: event.timeStamp });
      },
      { capture: true }
    );
  }
  let marked = 0;
  const matching = (roots: string, selector: string): Element[] =>
    [...document.querySelectorAll(roots)].flatMap((root) => [
      ...(root.matches(selector) ? [root] : []),
      ...root.querySelectorAll(selector),
    ]);
  /** Registers each declared element-mode candidate on first sight. An element that lacks a
   *  target's words then is never registered for that target. A token's targets are fixed. */
  const markRows = () => {
    const current = arm;
    if (current === undefined) return;
    const fresh = new Map<Element, Set<number>>();
    current.paints.forEach((paint, target) => {
      const seen = unmatched[target];
      if (paint.mode !== "element" || seen === undefined) return;
      for (const row of matching(current.scope, paint.selector)) {
        const candidates =
          paint.elementProvenance === undefined ? [row, ...row.querySelectorAll("*")] : [row];
        for (const element of candidates) {
          if (seen.has(element)) continue;
          const held = tokens.get(element);
          if (held?.serial === serial) {
            if (!held.targets.has(target)) seen.add(element);
            continue;
          }
          if (!(element.textContent ?? "").includes(paint.text)) {
            seen.add(element);
            continue;
          }
          const targets = fresh.get(element) ?? new Set<number>();
          targets.add(target);
          fresh.set(element, targets);
        }
      }
    });
    for (const [element, targets] of fresh) {
      const token = `dispatch-act-${serial}-${marked++}`;
      tokens.set(element, { serial, targets, token, registeredAt: performance.now() });
      element.setAttribute("elementtiming", token);
      for (const target of targets) registered[target]?.push(token);
    }
  };
  /** Whether `row` renders `text`: rendered text (`innerText`) excludes display:none and
   *  visibility:hidden text, then the deepest element holding all the words passes the
   *  browser's own opacity, visibility and content-visibility check, ancestors included. */
  const renders = (row: Element, text: string): boolean => {
    if (!(row instanceof HTMLElement) || !row.innerText.includes(text)) return false;
    let holder = row;
    for (;;) {
      const child = [...holder.children].find(
        (one): one is HTMLElement => one instanceof HTMLElement && one.innerText.includes(text)
      );
      if (child === undefined) break;
      holder = child;
    }
    return (
      typeof holder.checkVisibility === "function" &&
      holder.checkVisibility({
        contentVisibilityAuto: true,
        opacityProperty: true,
        visibilityProperty: true,
      })
    );
  };
  const contentRows = (paint: ActPaint): Element[] =>
    arm === undefined
      ? []
      : matching(arm.scope, paint.selector).filter((row) => renders(row, paint.text));
  /** Each frame target joins the group of its canonical answer set. A group gets the first frame
   *  whose DOM renders all of its names after all of its answers. Groups never share a stamp. */
  const watchFrames = () => {
    const current = arm;
    if (current === undefined) return;
    const generation = serial;
    const groups = new Map<
      string,
      { readonly reads: readonly string[]; readonly targets: number[] }
    >();
    current.paints.forEach((paint, target) => {
      if (paint.mode !== "frame") return;
      const reads = [...new Set(paint.reads)].sort();
      const key = JSON.stringify(reads);
      const group = groups.get(key) ?? { reads, targets: [] };
      group.targets.push(target);
      groups.set(key, group);
    });
    const pending = new Set(groups.values());
    if (pending.size === 0) return;
    const frame = (at: number) => {
      if (generation !== serial) return;
      flush();
      const act = input[0]?.at;
      // A declared DOM/frame measurement, not inferred text-paint evidence.
      if (act !== undefined) {
        for (const group of pending) {
          const answered = group.reads.every((path) =>
            resources.some(
              (entry) =>
                entry.path === path &&
                entry.startTime >= act &&
                entry.responseEnd > 0 &&
                entry.responseEnd <= at
            )
          );
          if (!answered) continue;
          const drawn = group.targets.every((target) => {
            const paint = current.paints[target];
            return paint !== undefined && contentRows(paint).length > 0;
          });
          if (!drawn) continue;
          for (const target of group.targets) frames.push({ target, at });
          pending.delete(group);
          answerWaiters();
        }
      }
      if (pending.size > 0) frameHandle = scope.requestAnimationFrame(frame);
    };
    frameHandle = scope.requestAnimationFrame(frame);
  };
  // Attribute changes are deliberately not observed. Marking never causes a measurement loop.
  const mutations = new MutationObserver((records) => {
    noteInsertions(records);
    markRows();
  });
  mutations.observe(document, { subtree: true, childList: true, characterData: true });
  scope.__dispatchActTiming = {
    arm(options) {
      flush();
      noteInsertions(mutations.takeRecords());
      // A wait reads the arm it began in, so a new arm ends it unanswered.
      for (const end of [...waiters]) end(false);
      serial += 1;
      scope.cancelAnimationFrame(frameHandle);
      marked = 0;
      input = [];
      clickedAt = undefined;
      events = [];
      paints = [];
      resources = [];
      startedReads = [];
      frames = [];
      arm = options;
      unmatched = options.paints.map(() => new WeakSet<Element>());
      registered = options.paints.map(() => []);
      armedAt = performance.now();
      // Generic hidden content remains eligible for its first native paint. Opt-in strict
      // targets additionally require their own first insertion after this arm's trusted click.
      markRows();
      watchFrames();
    },
    read() {
      if (arm === undefined) throw new Error("Act timing was not armed");
      flush();
      return {
        supported,
        armedAt,
        input,
        events,
        paints,
        frames,
        required: arm,
        resources,
        startedReads: [...startedReads],
        content: arm.paints.map((paint, target) => ({
          text: paint.text,
          present: contentRows(paint).length > 0,
          tokens: [...(registered[target] ?? [])],
        })),
      };
    },
    painted(timeoutMs) {
      const current = arm;
      if (current === undefined) throw new Error("Act timing was not armed");
      flush();
      if (recordedDrawn(current)) return Promise.resolve(true);
      const { promise, resolve } = Promise.withResolvers<boolean>();
      const end = (painted: boolean) => {
        waiters.delete(end);
        clearTimer(timer);
        resolve(painted);
      };
      const timer = setTimer(() => end(false), timeoutMs);
      waiters.add(end);
      return promise;
    },
  };
  // Hold the observers for the document's lifetime.
  void observers;
}

export interface ActVerdict {
  readonly pass: boolean;
  readonly errors: readonly string[];
  readonly acknowledgment: number | "below 16 ms" | null;
  readonly requests: readonly {
    readonly path: string;
    readonly ms: number;
    readonly fromEventMs: number;
    readonly fromParentMs?: number;
  }[];
  readonly rows: readonly {
    readonly text: string;
    readonly ms: number;
    readonly mode: "element" | "frame";
    readonly from: "answer" | "act";
    readonly at: number;
  }[];
  readonly bindings?: readonly ActBatchBinding[];
}

/** Resolves fixed member ownership from send order alone. No DOM, paint, delay or visibility
 * participates. An absent conditional path is reported, never credited as an exercised pass. */
export function resolveActBatches(seen: ActSnapshot) {
  const errors: string[] = [];
  const bindings: ActBatchBinding[] = [];
  const targetReads = new Map<number, string[]>();
  const rules = seen.required.batches ?? [];
  const at = seen.input[0]?.at ?? Number.POSITIVE_INFINITY;
  const held = seen.required.heldReads ?? [];
  for (const read of held) {
    if (
      !read.provenance ||
      read.responseEnd <= 0 ||
      read.responseEnd > seen.armedAt ||
      read.startTime > read.responseEnd
    ) {
      errors.push(`Invalid prepress answer provenance: ${read.path}`);
    }
    if (held.filter((other) => other.path === read.path).length !== 1)
      errors.push(`Ambiguous prepress answer provenance: ${read.path}`);
  }
  const semanticIds = new Set<string>();
  seen.required.paints.forEach((paint, target) => {
    if (paint.batch === undefined) return;
    const owners = rules.filter(
      (rule) => rule.id === paint.batch?.rule && rule.members.includes(paint.batch.member)
    );
    if (owners.length !== 1 || !paint.id || semanticIds.has(paint.id) || paint.mode !== "element")
      errors.push(`Invalid conditional target declaration: ${paint.id ?? paint.text}`);
    if (paint.id) semanticIds.add(paint.id);
    targetReads.set(target, []);
  });
  for (const rule of rules) {
    if (
      rules.filter((other) => other.id === rule.id || other.pathname === rule.pathname).length !== 1
    )
      errors.push(`Ambiguous batch rule: ${rule.id}`);
    if (new Set(rule.members).size !== rule.members.length)
      errors.push(`Duplicate declared batch member: ${rule.id}`);
    const remaining = seen.resources.filter((entry) => entry.startTime >= at);
    const sends = seen.startedReads?.filter((entry) => entry.startTime >= at);
    const occurrences = (sends ?? [...remaining]).map((send) => {
      const index = remaining.findIndex((entry) => entry.path === send.path);
      const response = index < 0 ? undefined : remaining.splice(index, 1)[0];
      return { ...send, responseEnd: response?.responseEnd ?? 0 };
    });
    if (sends !== undefined) occurrences.push(...remaining);
    const owned = new Set<string>();
    const matched: ActBatchBinding["occurrences"][number][] = [];
    for (const entry of occurrences) {
      const url = new URL(entry.path, "http://act.invalid");
      if (url.pathname !== rule.pathname) continue;
      const members = (url.searchParams.get("ids") ?? "").split(",");
      const validQuery =
        url.searchParams.getAll("ids").length === 1 &&
        [...url.searchParams.keys()].every((key) => key === "ids");
      if (!validQuery || members.some((id) => !id || !rule.members.includes(id)))
        errors.push(`Unknown batch or member for ${rule.id}: ${entry.path}`);
      if (new Set(members).size !== members.length || members.some((id) => owned.has(id)))
        errors.push(`Repeated batch member for ${rule.id}: ${entry.path}`);
      if (entry.responseEnd === 0)
        errors.push(`Batch request has no completed answer: ${entry.path}`);
      for (const member of members) {
        owned.add(member);
        const targets = seen.required.paints.flatMap((paint, target) =>
          paint.batch?.rule === rule.id && paint.batch.member === member ? [target] : []
        );
        if (targets.length === 0)
          errors.push(`Batch member has no declared body fields: ${rule.id}/${member}`);
        for (const target of targets) targetReads.get(target)?.push(entry.path);
      }
      matched.push({ ...entry, members });
    }
    bindings.push({
      rule: rule.id,
      status: matched.length === 0 ? "not triggered" : "triggered",
      paths: matched.map(({ path }) => path),
      occurrences: matched,
    });
  }
  return { bindings, errors, targetReads };
}

/** Judges every required request and content target in its declared mode. Element mode requires
 * actual renderTime. Frame mode requires its own recorded frame. Neither substitutes for the other. */
export function judgeActTiming(
  seen: ActSnapshot,
  limit = 200,
  options: {
    /** Only counts proven independent by attributeActGets, never an allowance inferred from a URL. */
    readonly allowExtraPaths?: readonly { readonly path: string; readonly count: number }[];
    /** Native consumers may retain their existing acknowledgment and original-click send
     *  checks, using this same instrument/judge only for the answer-to-content measurement. */
    readonly contentOnly?: boolean;
  } = {}
): ActVerdict {
  const errors: string[] = [];
  for (const type of ["event", "element", "resource"]) {
    if (!seen.supported.includes(type)) errors.push(`Missing ${type} observer support`);
  }
  const first = seen.input[0];
  if (first === undefined) {
    return {
      pass: false,
      errors: [...errors, "No trusted input reached the armed control"],
      acknowledgment: null,
      requests: [],
      rows: [],
    };
  }
  const at = first.at;
  const resolved = resolveActBatches(seen);
  errors.push(...resolved.errors);
  const held = seen.required.heldReads ?? [];
  // Event Timing timestamps can be quantized. Match captured trusted events by name and time,
  // then include the other entries in the same nonzero interaction, never an unrelated click.
  const matched = seen.events.filter((entry) =>
    seen.input.some(
      (input) => input.name === entry.name && Math.abs(input.at - entry.startTime) <= 8
    )
  );
  const ids = new Set(matched.map((entry) => entry.interactionId).filter((id) => id !== 0));
  const events = seen.events.filter(
    (entry) => matched.includes(entry) || ids.has(entry.interactionId)
  );
  const acknowledgment =
    events.length === 0
      ? "below 16 ms"
      : Math.max(...events.map((entry) => entry.startTime + entry.duration)) - at;
  if (!options.contentOnly && typeof acknowledgment === "number" && acknowledgment > limit)
    errors.push(`act→acknowledgment ${acknowledgment} ms > ${limit} ms`);
  const paths = new Set([
    ...seen.required.reads,
    ...(seen.required.chainedReads ?? []).map(({ path }) => path),
    ...resolved.bindings.flatMap((binding) => binding.paths),
  ]);
  const requests = (options.contentOnly ? [] : [...paths]).flatMap<ActVerdict["requests"][number]>(
    (path) => {
      const reads = seen.resources
        .filter((entry) => entry.path === path && entry.startTime >= at)
        .sort((left, right) => left.startTime - right.startTime);
      // A held dependency is provenance for content, not a demand for a nonexistent new read.
      if (reads.length === 0 && held.some((entry) => entry.path === path)) return [];
      // Details' initial steps read is still required. Only its verified useCatchUp reads are extra.
      const extra = /^\/api\/v1\/issues\/[^/]+\/steps$/.test(path)
        ? (options.allowExtraPaths?.find((entry) => entry.path === path)?.count ?? 0)
        : 0;
      const expected = 1 + extra;
      if (reads.length !== expected)
        errors.push(
          `Required request ${path}: expected ${expected === 1 ? "once" : expected}, found ${reads.length}`
        );
      const chain = seen.required.chainedReads?.find((entry) => entry.path === path);
      const parents = chain?.after.map(
        (parent) =>
          seen.resources.find((entry) => entry.path === parent && entry.startTime >= at) ??
          held.find((entry) => entry.path === parent)
      );
      const parentsAnswered =
        parents !== undefined &&
        parents.length > 0 &&
        parents.every((entry) => entry !== undefined && entry.responseEnd > 0);
      if (chain !== undefined && !parentsAnswered)
        errors.push(`Chained request ${path} has no completed parent answer`);
      return reads.map((entry, index) => {
        const fromEventMs = entry.startTime - at;
        if ((index === 0 || index > extra) && fromEventMs > limit)
          errors.push(`act→request ${path}: ${fromEventMs} ms > ${limit} ms`);
        if (entry.responseEnd === 0)
          errors.push(`Required request ${path} has no completed answer`);
        return {
          path,
          ms: fromEventMs,
          fromEventMs,
          ...(parentsAnswered
            ? {
                fromParentMs:
                  entry.startTime - Math.max(...parents.map((parent) => parent?.responseEnd ?? 0)),
              }
            : {}),
        };
      });
    }
  );
  const rows = seen.required.paints.flatMap<ActVerdict["rows"][number]>((paint, index) => {
    if (paint.elementProvenance !== undefined && paint.mode !== "element") {
      errors.push(`Strict inserted-element content must declare ELEMENT mode: ${paint.text}`);
      return [];
    }
    const bound = resolved.targetReads.get(index) ?? [];
    if (paint.batch !== undefined && bound.length === 0 && paint.reads.length === 0) return [];
    const reads = [...paint.reads, ...bound];
    const content = seen.content[index];
    if (content === undefined || !content.present) {
      errors.push(`Required content not drawn: ${paint.selector}: ${paint.text}`);
      return [];
    }
    // Held/no-read content has no answer timestamp and no answer→rows interval.
    if (paint.mode === "held") {
      if (paint.reads.length !== 0) errors.push(`Held content declares a read: ${paint.text}`);
      return [];
    }
    if (paint.mode === "frame" && paint.reads.length === 0) {
      errors.push(`Frame content declares no answer: ${paint.text}`);
      return [];
    }
    const answers = reads.map(
      (path) =>
        seen.resources.find((entry) => entry.path === path && entry.startTime >= at) ??
        held.find((entry) => entry.path === path)
    );
    if (answers.some((entry) => entry === undefined || entry.responseEnd === 0)) {
      errors.push(`Required content has no completed answer: ${paint.text}`);
      return [];
    }
    const latestAnswer = Math.max(0, ...answers.map((entry) => entry?.responseEnd ?? 0));
    const fromAct = reads.length === 0 || latestAnswer < at;
    const answer = Math.max(at, latestAnswer);
    if (paint.mode === "frame") {
      const frame = seen.frames.find((frame) => frame.target === index);
      if (frame === undefined || frame.at <= 0 || frame.at < answer) {
        errors.push(
          `No post-answer frame for declared frame-mode content: ${paint.selector}: ${paint.text}`
        );
        return [];
      }
      const ms = frame.at - answer;
      if (ms > limit) errors.push(`answer→rows ${paint.text}: ${ms} ms > ${limit} ms`);
      return [
        { text: paint.text, ms, at: frame.at, mode: "frame" as const, from: "answer" as const },
      ];
    }
    const entries = seen.paints.filter(
      (entry) =>
        content.tokens.includes(entry.token) &&
        entry.renderTime > 0 &&
        entry.renderTime >= answer &&
        (paint.elementProvenance === undefined ||
          seen.input.some(
            (input) =>
              input.name === "click" &&
              entry.element !== undefined &&
              entry.element.token === entry.token &&
              entry.element.insertedAfterClick &&
              entry.element.insertedAt !== null &&
              entry.element.insertedAt > input.at &&
              entry.element.insertedAt <= entry.element.registeredAt &&
              entry.element.registeredAt < entry.renderTime &&
              entry.renderTime > input.at &&
              entry.element.textContent.includes(paint.text)
          ))
    );
    if (entries.length === 0) {
      errors.push(
        `No actual ${fromAct ? "post-act" : "post-answer"} Element Timing renderTime for a token registered with ${paint.selector}: ${paint.text}. A placeholder, later match or reused text block is not evidence.`
      );
      return [];
    }
    const renderTime = Math.min(...entries.map((entry) => entry.renderTime));
    const ms = renderTime - answer;
    if (ms > limit)
      errors.push(`${fromAct ? "act→rows" : "answer→rows"} ${paint.text}: ${ms} ms > ${limit} ms`);
    return [
      {
        text: paint.text,
        ms,
        at: renderTime,
        mode: "element" as const,
        from: fromAct ? ("act" as const) : ("answer" as const),
      },
    ];
  });
  return {
    pass: errors.length === 0,
    errors,
    acknowledgment,
    requests,
    rows,
    ...(seen.required.batches === undefined ? {} : { bindings: resolved.bindings }),
  };
}

export async function armAct(page: Page, options: ActArm): Promise<void> {
  await page.evaluate((options) => {
    if (window.__dispatchActTiming === undefined)
      throw new Error("Act Timing observers were not installed");
    window.__dispatchActTiming.arm(options);
  }, options);
}

export function readAct(page: Page): Promise<ActSnapshot> {
  return page.evaluate(() => {
    if (window.__dispatchActTiming === undefined)
      throw new Error("Act Timing observers were not installed");
    return window.__dispatchActTiming.read();
  });
}

/** Waits in one `page.evaluate` on the instrument's own record until the armed act's declared
 *  targets are drawn (`painted`), with no polling from the test's side, so nothing the harness
 *  runs in the page joins the window the act is timed over. `false` is a wait that timed out. */
export function waitForActPainted(page: Page, timeoutMs: number): Promise<boolean> {
  return page.evaluate((timeoutMs) => {
    if (window.__dispatchActTiming === undefined)
      throw new Error("Act Timing observers were not installed");
    return window.__dispatchActTiming.painted(timeoutMs);
  }, timeoutMs);
}
