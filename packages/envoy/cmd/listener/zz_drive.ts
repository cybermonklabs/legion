const { createEnvoyClient } = await import(`${process.env.CLIENT_ROOT}/packages/envoy-client/src/transport.ts`);
const role = process.env.ROLE!;
const topic = `notifications.role.${role}`;
const waits: string[] = [];
const seen: { path: string; status: number; retryAfter: string | null }[] = [];
const client = createEnvoyClient({
  baseUrl: process.env.URL_LISTENER!,
  retryDelayMs: 20,
  fetch: async (input: any, init: any) => {
    const response = await fetch(input, init);
    seen.push({ path: new URL(String(input)).pathname, status: response.status, retryAfter: response.headers.get("retry-after") });
    return response;
  },
  credential: { headers: () => ({ authorization: `Bearer ${process.env.TOKEN}` }), secret: () => process.env.TOKEN!, allowAnonymousFallback: false },
});
const A = "ses_released_a", B = "ses_released_b";
const processOf = (id: string) => process.env.PROC ?? `p-${id}`;
const say = (line: object) => console.log(`CLIENT ${JSON.stringify(line)}`);
const act = async (name: string, run: () => Promise<unknown>) => {
  seen.length = 0;
  try {
    say({ act: name, answered: await run() });
  } catch (error: any) {
    say({ act: name, error: error.constructor.name, notSent: error.notSent, code: error.code, status: error.details?.status, tries: seen.length, retryAfter: seen.at(-1)?.retryAfter, text: String(error.message).slice(0, 260) });
  }
};
const holder = async () => { const held = await client.getRole(role); return { holder: held.holder, process: held.client_instance_id }; };
if (process.env.PHASE === "before") {
  for (const id of [A, B]) await client.subscribe({ sessionID: id, directory: "/released", topics: [], port: 0, title: id, driving: false, selfSubscribed: true, plugin: { name: "@sjawhar/pi-envoy", version: "38.3.0" }, transcriptSources: { kind: "none" }, delivery: { consumer: true, epoch: processOf(id) }, clientInstanceID: processOf(id) } as any);
  if (process.env.PROC === undefined) await act("claim before", () => client.setRole({ sessionID: A, role, clientInstanceID: `p-${A}` }));
  await act("holder before", holder);
}
if (process.env.PHASE === "acts") {
  await act("send", () => client.publish({ topic, message: "while it moves", sourceSessionID: B }));
  await act("soft claim", () => client.setRole({ sessionID: B, role, soft: true, clientInstanceID: `p-${B}` }));
  await act("hard claim", () => client.setRole({ sessionID: B, role, clientInstanceID: `p-${B}` }));
  await act("set-if-holder", () => client.setRole({ sessionID: A, role, clientInstanceID: `p-${A}`, retryUnansweredConditionally: true, retryState: { conditioned: true, legacy: false } }));
  await act("release", () => client.unsubscribe({ sessionID: A, topics: [topic], clientInstanceID: `p-${A}` }));
  await act("lookup", holder);
}
if (process.env.PHASE === "lost") {
  await act("lost claim", () => client.setRole({ sessionID: A, role, clientInstanceID: processOf(A), retryUnansweredConditionally: true }));
  say({ act: "lost claim's requests", seen });
}
if (process.env.PHASE === "after") await act("holder after", holder);
