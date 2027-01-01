import { harnessPorts } from "./harness-ports";

const dimension = 1536;

interface EmbedRequest {
  readonly input_type: string;
  readonly texts: readonly string[];
}

export interface FakeEmbedCall {
  readonly input_type: string;
  readonly texts: readonly string[];
}

export interface FakeEmbedCalls {
  readonly calls: readonly FakeEmbedCall[];
}

interface FakeEmbedderState {
  markers: readonly (readonly string[])[];
  calls: FakeEmbedCall[];
}

function emptyState(): FakeEmbedderState {
  return { calls: [], markers: [] };
}

let state = emptyState();

function hash(text: string): number {
  let value = 0x811c9dc5;
  for (const byte of new TextEncoder().encode(text)) {
    value = Math.imul(value ^ byte, 0x01000193) >>> 0;
  }
  return value;
}

function vectorOf(text: string): number[] {
  let seed = hash(text) || 1;
  const vector = new Array<number>(dimension);
  let length = 0;
  for (let index = 0; index < dimension; index++) {
    seed ^= seed << 13;
    seed >>>= 0;
    seed ^= seed >>> 17;
    seed ^= seed << 5;
    seed >>>= 0;
    const component = seed / 0xffffffff - 0.5;
    vector[index] = component;
    length += component * component;
  }
  const scale = 1 / Math.sqrt(length);
  return vector.map((component) => component * scale);
}

function keyOf(text: string): string {
  const lowered = text.toLowerCase();
  const group = state.markers.findIndex((words) => words.some((word) => lowered.includes(word)));
  return group === -1 ? text : `marker group ${group}`;
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: harnessPorts().fakeEmbedder.port,
  async fetch(request) {
    const url = new URL(request.url);
    if (
      request.method === "POST" &&
      url.pathname.startsWith("/model/") &&
      url.pathname.endsWith("/invoke")
    ) {
      const body = (await request.json()) as EmbedRequest;
      const texts = body.texts ?? [];
      state.calls.push({ input_type: body.input_type, texts: [...texts] });
      return Response.json({ embeddings: { float: texts.map((text) => vectorOf(keyOf(text))) } });
    }
    if (request.method === "GET" && url.pathname === "/__fixture/calls") {
      const body: FakeEmbedCalls = { calls: state.calls };
      return Response.json(body);
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/markers") {
      const markers = (await request.json()) as string[][];
      state = {
        ...state,
        markers: markers.map((words) => words.map((word) => word.toLowerCase())),
      };
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/calls") {
      state = { ...state, calls: [] };
      return Response.json({ ok: true });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/reset") {
      state = emptyState();
      return Response.json({ ok: true });
    }
    if (url.pathname === "/healthz") return Response.json({ ok: true });
    return Response.json({ message: "not found" }, { status: 404 });
  },
});

console.log(`fake embedder listener on 127.0.0.1:${server.port}`);
