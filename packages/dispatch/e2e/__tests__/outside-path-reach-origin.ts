import { type Serving, serveFakeHost } from "./fake-host-server";

export interface Answers {
  health: number;
  projects: number;
  refusal: unknown;
}

export interface Seen {
  method: string;
  path: string;
  credential: string | null;
}

function serveFake({ health, projects, refusal }: Answers): Serving<Seen> {
  const seen: Seen[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    idleTimeout: 0,
    fetch(request) {
      const { pathname } = new URL(request.url);
      const credential = request.headers.get("authorization") ?? request.headers.get("cookie");
      seen.push({ method: request.method, path: pathname, credential });
      if (pathname === "/healthz") return Response.json({ ok: health === 200 }, { status: health });
      if (pathname === "/api/v1/projects") {
        const status = credential === null ? projects : 200;
        if (status === 302) return Response.redirect("https://accounts.example/signin", 302);
        return Response.json(status === 200 ? [] : refusal, { status });
      }
      return Response.json({ code: "NOT_FOUND" }, { status: 404 });
    },
  });
  return { port: Number(server.url.port), seen };
}

if (import.meta.main) await serveFakeHost(serveFake);
