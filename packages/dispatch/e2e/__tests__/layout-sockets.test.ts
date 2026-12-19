import { beforeEach, expect, test } from "bun:test";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname } from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Page, TestInfo, WebSocketRoute } from "@playwright/test";

import { routeLayoutSockets } from "../layout-sockets";
import { recordingPath, recordingsDirectoryVariable } from "../stub/recordings";
import { stubRecordVariable } from "../stub/selection";

type Message = string | Buffer;
type MessageHandler = (message: Message) => void;

interface Endpoint {
  readonly sent: Message[];
  onMessage(handler: MessageHandler): void;
  send(message: Message): void;
  receive(message: Message): void;
}

function endpoint(): Endpoint {
  let receive: MessageHandler | undefined;
  const sent: Message[] = [];
  return {
    sent,
    onMessage(handler: MessageHandler) {
      receive = handler;
    },
    send(message: Message) {
      sent.push(message);
    },
    receive(message: Message) {
      if (receive === undefined) throw new Error("the socket has no message handler");
      receive(message);
    },
  };
}

function socketRoutes() {
  const routes: { match: RegExp; handle: (socket: WebSocketRoute) => void }[] = [];
  return {
    page: {
      async routeWebSocket(match: RegExp, handle: (socket: WebSocketRoute) => void) {
        routes.push({ match, handle });
      },
    } as unknown as Page,
    open() {
      const url = "ws://dispatch.example.test/ws/live";
      const route = routes.find(({ match }) => match.test(url));
      if (route === undefined) throw new Error("the live socket has no route");
      const page = endpoint();
      const server = endpoint();
      route.handle({
        ...page,
        url: () => url,
        connectToServer: () => server,
      } as unknown as WebSocketRoute);
      return { page, server };
    },
  };
}

function subscribe(socket: Endpoint, sub: string, view: object): void {
  socket.receive(JSON.stringify({ type: "subscribe", sub, view }));
}

const directories = temporaryDirectories("layout-sockets");
restoreEnvironment([recordingsDirectoryVariable, stubRecordVariable]);
beforeEach(() => {
  process.env[recordingsDirectoryVariable] = directories();
  process.env[stubRecordVariable] = "1";
});

const testInfo = {
  project: { name: "stub-layout" },
  titlePath: ["layout-rule.stub.e2e.ts", "socket subscriptions"],
} as TestInfo;

const eventsView = { kind: "events" };
const agentView = { kind: "agent", session_id: "agent-session" };
const event = JSON.parse(
  readFileSync(new URL("../../../contracts/fixtures/live/event.json", import.meta.url), "utf8")
) as Record<string, unknown>;

const firstStart =
  '{"type":"events_start","sub":"recorded-feed","since":"41","replay_complete":true}';
const secondStart =
  '{"type":"events_start","sub":"recorded-feed","since":"51","replay_complete":true}';
const lastStart =
  '{"type":"events_start","sub":"recorded-feed","since":"61","replay_complete":true}';
const firstResponder =
  '{"type":"agent","sub":"recorded-agent","event":"responder","data":{"v":1,"responding":true}}';
const secondResponder =
  '{"type":"agent","sub":"recorded-agent","event":"responder","data":{"v":1,"responding":false}}';
const firstReplay =
  '{"type":"agent","sub":"recorded-agent","event":"replay","data":{"text":"first"}}';
const secondReplay =
  '{"type":"agent","sub":"recorded-agent","event":"replay","data":{"text":"second"}}';
const futureFrame = '{"type":"future","sub":"recorded-agent","data":{"kept":true}}';

test("records and replays each view's subscriptions in their own order", async () => {
  const path = recordingPath(testInfo, ".sockets.json");
  mkdirSync(dirname(path), { recursive: true });
  const recording = socketRoutes();
  const keep = await routeLayoutSockets(recording.page, testInfo);
  const first = recording.open();
  subscribe(first.page, "recorded-feed", eventsView);
  subscribe(first.page, "recorded-agent", agentView);
  const second = recording.open();
  subscribe(second.page, "recorded-feed", eventsView);
  subscribe(second.page, "recorded-agent", agentView);

  // A later load can answer before an earlier subscription's last frame arrives.
  second.server.receive(secondStart);
  second.server.receive(secondResponder);
  first.server.receive(firstResponder);
  first.server.receive(firstStart);
  const feedEvent = JSON.stringify({ ...event, sub: "recorded-feed" });
  first.server.receive(feedEvent);
  second.server.receive(secondReplay);
  first.server.receive(firstReplay);
  first.server.receive(futureFrame);
  subscribe(first.page, "recorded-feed", eventsView);
  subscribe(first.page, "recorded-feed", eventsView);
  first.server.receive(lastStart);
  keep();

  process.env[stubRecordVariable] = "0";
  const replay = socketRoutes();
  await routeLayoutSockets(replay.page, testInfo);
  const firstPage = replay.open().page;
  subscribe(firstPage, "page-agent-1", agentView);
  subscribe(firstPage, "page-feed-1", eventsView);
  expect(firstPage.sent.map((frame) => JSON.parse(String(frame)))).toEqual([
    {
      type: "agent",
      sub: "page-agent-1",
      event: "responder",
      data: { v: 1, responding: true },
    },
    { type: "agent", sub: "page-agent-1", event: "replay", data: { text: "first" } },
    { type: "future", sub: "page-agent-1", data: { kept: true } },
    { type: "events_start", sub: "page-feed-1", since: "41", replay_complete: true },
  ]);

  const secondPage = replay.open().page;
  subscribe(secondPage, "page-feed-2", eventsView);
  subscribe(secondPage, "page-agent-2", agentView);
  expect(secondPage.sent.map((frame) => JSON.parse(String(frame)))).toEqual([
    { type: "events_start", sub: "page-feed-2", since: "51", replay_complete: true },
    {
      type: "agent",
      sub: "page-agent-2",
      event: "responder",
      data: { v: 1, responding: false },
    },
    { type: "agent", sub: "page-agent-2", event: "replay", data: { text: "second" } },
  ]);

  const later = replay.open().page;
  subscribe(later, "page-feed-3", eventsView);
  expect(later.sent).toEqual([]);
  subscribe(later, "page-feed-4", eventsView);
  subscribe(later, "page-feed-5", eventsView);
  subscribe(later, "page-agent-3", agentView);
  later.receive('{"type":"unsubscribe","sub":"page-agent-3"}');
  later.receive('{"type":"heartbeat"}');
  expect(later.sent.map((frame) => JSON.parse(String(frame)))).toEqual([
    { type: "events_start", sub: "page-feed-4", since: "61", replay_complete: true },
    { type: "events_start", sub: "page-feed-5", since: "61", replay_complete: true },
    {
      type: "agent",
      sub: "page-agent-3",
      event: "responder",
      data: { v: 1, responding: false },
    },
    { type: "agent", sub: "page-agent-3", event: "replay", data: { text: "second" } },
    { type: "heartbeat" },
  ]);
});
