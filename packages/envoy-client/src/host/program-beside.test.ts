import { afterEach, expect, test } from "bun:test";
import { join } from "node:path";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { programBesideAt, registryBeside } from "./program-beside";

const INFRA = "notifications.team.infra.all";
const ROLE = "notifications.role.lead";
const prefix = "program-beside";

const servers: { stop: (closeActive?: boolean) => Promise<void> }[] = [];
afterEach(async () => {
  for (const server of servers.splice(0)) await server.stop(true);
});
const makeDirectory = temporaryDirectories(prefix, {
  root: socketRoot("the socket of program-beside.test.ts", (parent) =>
    socketPathRefusal(join(parent, `${prefix}-XXXXXX`, "agent.sock"))
  ),
});

function programSaying(answer: () => Response) {
  const socket = join(makeDirectory(), "agent.sock");
  const asked: string[] = [];
  servers.push(
    Bun.serve({
      unix: socket,
      fetch: async (request) => {
        const { pathname } = new URL(request.url);
        asked.push(`${request.method} ${pathname} ${await request.text()}`.trim());
        return answer();
      },
    })
  );
  return { asked, program: programBesideAt(socket, 1) };
}

test("each call asks its own route and gives the program's answer", async () => {
  const subscribed = { added: [INFRA], already: [], refused: [], warnings: ["one warning"] };
  const unsubscribed = { removed: [INFRA], kept: [], registration_error: "not connected" };
  const session = {
    session: "ses_one",
    machine_id: "machine",
    dir: "/work",
    topics: [{ topic: INFRA, source: "both" }],
  };
  const messages = [{ id: "m-1", text: "Use main." }];
  const answers: unknown[] = [
    subscribed,
    unsubscribed,
    unsubscribed,
    { role: "lead", released: "reader", warnings: [] },
    session,
    { messages },
  ];
  const { asked, program } = programSaying(() => Response.json(answers.shift()));
  expect(await program.subscribe([INFRA])).toEqual(subscribed);
  expect(await program.unsubscribe([INFRA])).toEqual(unsubscribed);
  expect(await program.unsubscribe(undefined)).toEqual(unsubscribed);
  expect(await program.takeRole("lead")).toEqual({ released: "reader", warnings: [] });
  expect(await program.session()).toMatchObject(session);
  expect(await program.inbox()).toEqual(messages);
  expect(asked).toEqual([
    `POST /subscribe {"topics":["${INFRA}"]}`,
    `POST /unsubscribe {"topics":["${INFRA}"]}`,
    "POST /unsubscribe {}",
    'POST /role {"role":"lead"}',
    "GET /session",
    "GET /inbox",
  ]);
});

test("an unsubscribe that names no topic removes none, though the program reads an empty list as all", async () => {
  const { asked, program } = programSaying(() => Response.json({ removed: [INFRA], kept: [] }));
  expect(await program.unsubscribe([])).toEqual({ removed: [], kept: [] });
  expect(asked).toEqual([]);
});

test("the registry beside the program claims a role and asks nothing, and only a topic goes on to the program", async () => {
  const { asked, program } = programSaying(() => Response.json({ removed: [INFRA], kept: [] }));
  const registry = registryBeside(program, () => "ses_one");
  const clientInstanceID = "instance";
  const sessionID = "ses_one";
  expect(await registry.setRole({ sessionID, role: "lead", clientInstanceID })).toEqual({
    claimed: true,
    warnings: [],
  });
  expect(await registry.getRole("lead")).toMatchObject({ holder: sessionID, state: "live" });
  await registry.unsubscribe({ sessionID, topics: [ROLE], clientInstanceID });
  expect(asked).toEqual([]);
  await registry.unsubscribe({ sessionID, topics: [ROLE, INFRA], clientInstanceID });
  expect(asked).toEqual([`POST /unsubscribe {"topics":["${INFRA}"]}`]);
});

test("the program's refusal is the call's error, and the call is not repeated", async () => {
  const error = "another session holds the role";
  const { asked, program } = programSaying(() =>
    Response.json({ code: "role_held", error }, { status: 409 })
  );
  await expect(program.takeRole("lead")).rejects.toThrow(error);
  expect(asked).toHaveLength(1);
});

test("a program that does not answer, and one that is not there to ask, are named", async () => {
  const silent = programBesideAt(join(makeDirectory(), "agent.sock"), 2);
  await expect(silent.inbox()).rejects.toThrow("Envoy's program does not answer: ");
  await expect(programBesideAt("").inbox()).rejects.toThrow(
    "Envoy's program beside the agent cannot be asked: ENVOY_AGENT_SOCKET is not set"
  );
});

test("a call whose caller stops ends with the stop and is not tried again", async () => {
  const stopped = new AbortController();
  const waiting = programBesideAt(join(makeDirectory(), "agent.sock"), 2).inbox(stopped.signal);
  stopped.abort(new Error("the session stops"));
  await expect(waiting).rejects.toThrow("the session stops");
});
