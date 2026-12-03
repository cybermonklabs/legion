import type {
  AgentStreamFrame,
  AgentStreamReplay,
  LiveClientFrame,
  LiveServerFrame,
} from "@legion/contracts";

export interface PaintTarget {
  selector: string;
  text?: string;
}

export interface BrowserInstrumentOptions {
  origin: string;
  first: readonly PaintTarget[];
  issueKey?: string;
  live?: { sessionId: string; body: string; send: string; thread: string };
}

interface PaintStamp {
  before: number;
  at: number;
  source: "element" | "frame";
}

interface InputStamp {
  pointer: number | null;
  click: number;
}

interface ReplyStamp {
  id: string;
  userTurnId: string;
  replyId: string;
  seq: number;
  received: number;
  drawn: PaintStamp;
}

export type TimingStage = "first" | "press" | "ready" | "reply";
type Paint = "first" | "press" | "reply";

interface ResourceTiming {
  path: string;
  initiator: string;
  start: number;
  requestStart: number;
  responseStart: number;
  end: number;
  bytes: number;
}

interface FrameTiming {
  kind: string;
  at: number;
  socket: number;
  seq?: number;
  streaming?: boolean;
  text?: boolean;
}

export interface TimingSnapshot {
  timeOrigin: number;
  first?: PaintStamp;
  press?: { input: InputStamp; paint: PaintStamp };
  send?: InputStamp;
  reply?: ReplyStamp;
  marks: { name: string; at: number }[];
  tasks: { at: number; duration: number }[];
  resources: ResourceTiming[];
  frames: FrameTiming[];
  omitted: { tasks: number; resources: number; frames: number };
  blocked?: string;
}

interface BrowserInstruments {
  wait(stage: TimingStage, timeout: number): Promise<void>;
  armPress(control: string, result: readonly PaintTarget[]): void;
  armSend(): void;
  sendClicked(): boolean;
  snapshot(): TimingSnapshot;
}

declare global {
  interface Window {
    __expertPathTiming: BrowserInstruments;
  }
}

export function installBrowserInstruments({
  origin,
  first,
  issueKey,
  live,
}: BrowserInstrumentOptions): void {
  if (location.origin !== origin || window.top !== window) return;

  const record: TimingSnapshot = {
    timeOrigin: performance.timeOrigin,
    marks: [],
    tasks: [],
    resources: [],
    frames: [],
    omitted: { tasks: 0, resources: 0, frames: 0 },
  };
  const mark = (name: string, at = performance.now()) => record.marks.push({ name, at });
  const keepFrame = (frame: FrameTiming) => {
    if (record.frames.length < 256) record.frames.push(frame);
    else record.omitted.frames++;
  };
  const observe = (type: string, visit: (entry: PerformanceEntry) => void) => {
    if (!PerformanceObserver.supportedEntryTypes.includes(type)) return;
    const observer = new PerformanceObserver((list) => list.getEntries().forEach(visit));
    observer.observe({ type, buffered: true });
    return () => observer.takeRecords().forEach(visit);
  };
  const flushTasks = observe("longtask", ({ startTime, duration }) => {
    if (record.tasks.length < 128) record.tasks.push({ at: startTime, duration });
    else record.omitted.tasks++;
  });
  const flushResources = observe("resource", (entry) => {
    const path = new URL(entry.name);
    if (path.origin !== origin) return;
    if (record.resources.length >= 384) {
      record.omitted.resources++;
      return;
    }
    const timing = entry as PerformanceResourceTiming;
    record.resources.push({
      path: path.pathname,
      initiator: timing.initiatorType,
      start: timing.startTime,
      requestStart: timing.requestStart,
      responseStart: timing.responseStart,
      end: timing.responseEnd,
      bytes: timing.transferSize,
    });
  });

  const stamps: Partial<Record<Paint, PaintStamp>> = {};
  const elementPaints: Partial<Record<Paint, number>> = {};
  const flushPaints = observe("element", (entry) => {
    const { identifier, renderTime } = entry as PerformanceEntry & {
      identifier: string;
      renderTime: number;
    };
    if (identifier === "first" || identifier === "press" || identifier === "reply") {
      elementPaints[identifier] ??= renderTime;
    }
  });
  const channel = new MessageChannel();
  const afterPaint = new Map<Paint, () => void>();
  channel.port1.onmessage = ({ data }: MessageEvent<Paint>) => {
    afterPaint.get(data)?.();
    afterPaint.delete(data);
  };
  const stampPaint = (name: Paint, target: Element, done: (stamp: PaintStamp) => void) => {
    if (afterPaint.has(name) || stamps[name] !== undefined) return;
    const before = performance.now();
    const attribute = target.getAttribute("elementtiming");
    target.setAttribute("elementtiming", name);
    mark(`${name}-frame`, before);
    // The animation callback sees the render candidate; the queued task runs after that rendering opportunity.
    afterPaint.set(name, () => {
      const at = performance.now();
      if (attribute === null) target.removeAttribute("elementtiming");
      else target.setAttribute("elementtiming", attribute);
      const stamp: PaintStamp = { before, at, source: "frame" };
      stamps[name] = stamp;
      mark(`${name}-after-frame`, at);
      done(stamp);
    });
    channel.port2.postMessage(name);
  };

  const visible = (element: Element): boolean => {
    if (!element.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })) return false;
    const box = element.getBoundingClientRect();
    const x = Math.max(0, box.left);
    const y = Math.max(0, box.top);
    const width = Math.min(innerWidth, box.right) - x;
    const height = Math.min(innerHeight, box.bottom) - y;
    if (width <= 0 || height <= 0) return false;
    for (const fraction of [0.5, 0.2, 0.8]) {
      if (element.contains(document.elementFromPoint(x + width / 2, y + height * fraction))) {
        return true;
      }
    }
    return false;
  };
  const find = (targets: readonly PaintTarget[], match?: (element: Element) => boolean) => {
    for (const target of targets) {
      for (const element of document.querySelectorAll(target.selector)) {
        if ((match !== undefined && !match(element)) || !visible(element)) continue;
        const text = element.textContent?.trim();
        if (text && (target.text === undefined || text === target.text)) {
          return element;
        }
      }
    }
    return undefined;
  };

  let press: { control: string; result: readonly PaintTarget[]; input?: InputStamp } | undefined;
  let pointer: number | null = null;
  let sendArmed = false;
  let turn: { id: string; userTurnId: string; seq: number; socket: number } | undefined;
  let reply: { replyId: string; seq: number; received: number; settled: boolean } | undefined;
  let streamSocket: number | undefined;
  let responding = false;
  let replayed = false;
  let replaySeq = 0;
  let nextSocket = 0;
  const replayTurns = new Set<string>();
  const beforeSend = new Set<string>();
  const known = new Map<string, number>();
  const streaming = new Set<string>();
  const lostStream = (socket: number) => {
    if (streamSocket !== socket) return;
    if (record.send !== undefined && !ready("reply")) {
      block("agent stream changed during Send");
    }
    streamSocket = undefined;
    responding = false;
    replayed = false;
    replaySeq = 0;
    replayTurns.clear();
    known.clear();
    streaming.clear();
  };
  const ready = (stage: TimingStage): boolean => {
    switch (stage) {
      case "first":
        return record.first !== undefined;
      case "press":
        return record.press !== undefined;
      case "ready":
        return responding && replayed && streaming.size === 0 && record.first !== undefined;
      case "reply":
        return record.reply !== undefined && reply?.settled === true && streaming.size === 0;
    }
  };
  const waiters = new Set<() => void>();
  const notify = () => {
    for (const check of waiters) check();
  };
  const block = (kind: string) => {
    record.blocked ??= kind;
    notify();
  };
  let frameHandle = 0;
  const wake = () => {
    if (frameHandle === 0) frameHandle = requestAnimationFrame(tick);
  };
  const hasText = (message: Extract<AgentStreamFrame, { kind: "message" }>["message"]) =>
    message.parts.some((part) => part.type === "text" && part.text.trim() !== "");
  const apply = (frame: AgentStreamFrame) => {
    if (frame.kind !== "message" || frame.seq <= (known.get(frame.message.id) ?? -1)) return;
    known.set(frame.message.id, frame.seq);
    if (frame.message.streaming) streaming.add(frame.message.id);
    else streaming.delete(frame.message.id);
  };
  const liveFrame = (socket: number, frame: AgentStreamFrame, at: number) => {
    if (frame.v !== 1 || !Number.isSafeInteger(frame.seq)) return;
    const message = frame.kind === "message" ? frame.message : undefined;
    const text = message !== undefined && hasText(message);
    keepFrame({
      at,
      socket,
      kind:
        message === undefined
          ? "agent:frame"
          : message.role === "user"
            ? "agent:user"
            : "agent:assistant",
      seq: frame.seq,
      ...(message === undefined ? {} : { streaming: message.streaming, text }),
    });
    if (message === undefined) return;
    const prior = known.get(message.id);
    apply(frame);
    if (
      record.send === undefined ||
      at < record.send.click ||
      frame.seq <= replaySeq ||
      beforeSend.has(message.id)
    ) {
      return;
    }
    if (message.role === "user") {
      const id = message.dispatchMessageId;
      if (turn?.userTurnId === message.id) return;
      if (
        turn === undefined &&
        id !== undefined &&
        message.parts.length === 1 &&
        message.parts[0]?.type === "text" &&
        message.parts[0].text === live?.body
      ) {
        turn = { id, userTurnId: message.id, seq: frame.seq, socket };
        mark("user-turn-received", at);
      } else block("unexpected user turn during Send");
      return;
    }
    if (turn?.socket !== socket || frame.seq <= turn.seq) {
      if (text) block("assistant output arrived before its matching user turn");
      return;
    }
    if (reply?.replyId === message.id) {
      if (text && frame.seq < reply.seq) block("first assistant frames arrived out of order");
      if (!message.streaming && !reply.settled) {
        reply.settled = true;
        mark("assistant-settled", at);
      }
    } else if (reply === undefined && text && frame.seq >= (prior ?? 0)) {
      reply = { replyId: message.id, seq: frame.seq, received: at, settled: !message.streaming };
      mark("assistant-output-received", at);
      wake();
    } else if (reply !== undefined) block("another assistant turn followed Send");
  };

  const socketURL = new URL("/ws/live", origin);
  socketURL.protocol = socketURL.protocol === "https:" ? "wss:" : "ws:";
  const NativeWebSocket = window.WebSocket;
  window.WebSocket = class extends NativeWebSocket {
    #socket = ++nextSocket;
    #subscriptions = new Map<string, "events" | "legion_issue" | "agent">();

    constructor(url: string | URL, protocols?: string | string[]) {
      const path = new URL(url, location.href);
      if (path.origin !== socketURL.origin || path.pathname !== socketURL.pathname) {
        block("unexpected WebSocket destination");
        throw new DOMException(
          "The timing run only opens the Dispatch live socket",
          "SecurityError"
        );
      }
      super(url, protocols);
      keepFrame({ at: performance.now(), kind: "connect", socket: this.#socket });
      this.addEventListener("open", (event) => {
        keepFrame({ at: event.timeStamp, kind: "open", socket: this.#socket });
      });
      this.addEventListener("close", (event) => {
        keepFrame({ at: event.timeStamp, kind: "close", socket: this.#socket });
        lostStream(this.#socket);
        notify();
      });
      this.addEventListener("message", (event: MessageEvent<unknown>) => {
        // The listener runs before Dispatch's handlers, on the same browser clock as its input and paint.
        const at = event.timeStamp;
        try {
          if (typeof event.data !== "string") throw new Error();
          const frame = JSON.parse(event.data) as LiveServerFrame;
          if (
            frame.type === "agent" &&
            this.#subscriptions.get(frame.sub) === "agent" &&
            streamSocket === this.#socket
          ) {
            if (frame.event === "responder") {
              if (frame.data.v !== 1 || typeof frame.data.responding !== "boolean")
                throw new Error();
              responding = frame.data.responding;
              keepFrame({
                at,
                kind: responding ? "agent:responding" : "agent:silent",
                socket: this.#socket,
              });
              if (!responding && record.send !== undefined && !ready("reply")) {
                block("agent stopped responding during Send");
              }
            } else if (frame.event === "replay") {
              const replay = frame.data as AgentStreamReplay;
              if (
                replay.v !== 1 ||
                replay.session_id !== live?.sessionId ||
                !Array.isArray(replay.frames)
              ) {
                throw new Error();
              }
              if (record.send !== undefined && !ready("reply")) block("replay arrived during Send");
              for (const entry of replay.frames) {
                replaySeq = Math.max(replaySeq, entry.seq);
                apply(entry);
                if (
                  entry.kind === "message" &&
                  !entry.message.streaming &&
                  hasText(entry.message)
                ) {
                  replayTurns.add(entry.message.id);
                }
              }
              replayed = true;
              keepFrame({ at, kind: "agent:replay", socket: this.#socket, seq: replaySeq });
            } else if (frame.event === "frame") {
              liveFrame(this.#socket, frame.data as AgentStreamFrame, at);
            } else throw new Error();
          } else if (frame.type === "ended" || frame.type === "error") {
            keepFrame({ at, kind: frame.type, socket: this.#socket });
            if (frame.sub !== undefined && this.#subscriptions.get(frame.sub) === "agent") {
              lostStream(this.#socket);
            }
          } else if (
            frame.type === "heartbeat" ||
            frame.type === "events_start" ||
            frame.type === "event" ||
            frame.type === "snapshot" ||
            frame.type === "delta" ||
            frame.type === "freshness"
          ) {
            keepFrame({ at, kind: frame.type, socket: this.#socket });
          } else if (frame.type !== "agent") throw new Error();
        } catch {
          block("invalid Dispatch live frame");
        }
        notify();
      });
    }

    override send(data: string | ArrayBufferLike | Blob | ArrayBufferView): void {
      try {
        if (typeof data !== "string") throw new Error();
        const frame = JSON.parse(data) as LiveClientFrame;
        if (!/^[a-zA-Z0-9_-]{1,64}$/.test(frame.sub)) throw new Error();
        const keys = Object.keys(frame).length;
        if (frame.type === "subscribe") {
          if (
            frame.view.kind === "events" &&
            Object.keys(frame.view).length === 1 &&
            (frame.resume === undefined
              ? keys === 3
              : keys === 4 &&
                Object.keys(frame.resume).length === 1 &&
                "since" in frame.resume &&
                typeof frame.resume.since === "string" &&
                /^[0-9]+$/.test(frame.resume.since))
          ) {
            this.#subscriptions.set(frame.sub, "events");
          } else if (
            issueKey !== undefined &&
            frame.view.kind === "legion_issue" &&
            frame.view.issue === issueKey &&
            Object.keys(frame.view).length === 2 &&
            keys === (frame.resume === undefined ? 3 : 4)
          ) {
            this.#subscriptions.set(frame.sub, "legion_issue");
          } else if (
            frame.view.kind === "agent" &&
            live !== undefined &&
            frame.view.session_id === live.sessionId &&
            keys === 3 &&
            Object.keys(frame.view).length === 2
          ) {
            if (streamSocket !== undefined) lostStream(streamSocket);
            streamSocket = this.#socket;
            this.#subscriptions.set(frame.sub, "agent");
          } else throw new Error();
        } else if (
          frame.type === "unsubscribe" &&
          keys === 2 &&
          this.#subscriptions.has(frame.sub)
        ) {
          if (this.#subscriptions.get(frame.sub) === "agent") lostStream(this.#socket);
          this.#subscriptions.delete(frame.sub);
        } else throw new Error();
        keepFrame({ at: performance.now(), kind: frame.type, socket: this.#socket });
      } catch {
        block("blocked WebSocket client frame");
        return;
      }
      super.send(data);
    }
  };

  const onInput = (event: Event) => {
    if (!event.isTrusted || !(event.target instanceof Element)) return;
    const selector = sendArmed
      ? live?.send
      : press?.input === undefined
        ? press?.control
        : undefined;
    if (selector === undefined || event.target.closest(selector) === null) return;
    if (event.type === "pointerdown") {
      pointer = event.timeStamp;
      mark(sendArmed ? "send-pointerdown" : "press-pointerdown", pointer);
      return;
    }
    const input = { pointer, click: event.timeStamp };
    pointer = null;
    if (sendArmed) {
      if (!ready("ready")) {
        block("agent was no longer idle at Send");
        return;
      }
      for (const id of known.keys()) beforeSend.add(id);
      mark("send-click", input.click);
      record.send = input;
      sendArmed = false;
    } else if (press !== undefined) {
      mark("press-click", input.click);
      press.input = input;
      wake();
    }
  };
  window.addEventListener("pointerdown", onInput, true);
  window.addEventListener("click", onInput, true);

  const tick = () => {
    frameHandle = 0;
    if (record.first === undefined && (live === undefined || (responding && replayed))) {
      const target = find(first, (element) => {
        if (live === undefined) return true;
        const id = element.closest("[data-message-id]")?.getAttribute("data-message-id");
        return id != null && replayTurns.has(id);
      });
      if (target !== undefined)
        stampPaint("first", target, (stamp) => {
          record.first = stamp;
          notify();
        });
    }
    const input = press?.input;
    if (press !== undefined && input !== undefined && record.press === undefined) {
      const target = find(press.result);
      if (target !== undefined)
        stampPaint("press", target, (paint) => {
          record.press = { input, paint };
          notify();
        });
    }
    if (
      live !== undefined &&
      turn !== undefined &&
      reply !== undefined &&
      record.reply === undefined
    ) {
      const { replyId, seq, received } = reply;
      const { id, userTurnId } = turn;
      const selector = `${live.thread} [data-testid="agent-message-assistant"][data-message-id="${CSS.escape(replyId)}"]`;
      const target = find([{ selector: `${selector} > .dispatch-markdown` }]);
      if (target !== undefined)
        stampPaint("reply", target, (drawn) => {
          record.reply = { id, userTurnId, replyId, seq, received, drawn };
          notify();
        });
    }
    if (
      (record.first === undefined && !afterPaint.has("first")) ||
      (input !== undefined && record.press === undefined && !afterPaint.has("press")) ||
      (reply !== undefined && record.reply === undefined && !afterPaint.has("reply"))
    )
      wake();
  };
  wake();

  window.__expertPathTiming = {
    wait: (stage, timeout) => {
      const { promise, resolve, reject } = Promise.withResolvers<void>();
      const done = (failure?: string) => {
        clearTimeout(timer);
        waiters.delete(check);
        if (failure === undefined) resolve();
        else reject(new Error(failure));
      };
      const check = () => {
        if (record.blocked !== undefined) done(record.blocked);
        else if (ready(stage)) done();
      };
      const timer = setTimeout(() => done(`timed out waiting for ${stage}`), timeout);
      waiters.add(check);
      check();
      return promise;
    },
    armPress: (control, result) => {
      if (find(result) !== undefined) throw new Error("the press result was already visible");
      press = { control, result };
    },
    armSend: () => {
      if (!ready("ready")) throw new Error("the session is not idle with a live replay");
      sendArmed = true;
    },
    sendClicked: () => record.blocked === undefined && record.send !== undefined,
    snapshot: () => {
      flushTasks?.();
      flushResources?.();
      flushPaints?.();
      for (const name of ["first", "press", "reply"] as const) {
        const stamp = stamps[name];
        const rendered = elementPaints[name];
        if (
          stamp !== undefined &&
          rendered !== undefined &&
          rendered >= stamp.before &&
          rendered <= stamp.at
        ) {
          stamp.at = rendered;
          stamp.source = "element";
        }
      }
      return record;
    },
  };
}
