function setting(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === "") {
    throw new Error(`${name} is required`);
  }
  return value;
}

const upstream = setting("KIND_BROKER_FRONT_UPSTREAM");
const port = Number(setting("KIND_BROKER_FRONT_PORT"));

Bun.serve({
  hostname: "0.0.0.0",
  port,
  tls: {
    cert: Bun.file(setting("KIND_BROKER_FRONT_TLS_CERT")),
    key: Bun.file(setting("KIND_BROKER_FRONT_TLS_KEY")),
  },
  async fetch(request) {
    const url = new URL(request.url);
    const headers = new Headers(request.headers);
    headers.delete("host");
    headers.set("accept-encoding", "identity");
    try {
      const answer = await fetch(upstream + url.pathname + url.search, {
        method: request.method,
        headers,
        body:
          request.method === "GET" || request.method === "HEAD"
            ? undefined
            : await request.arrayBuffer(),
        redirect: "manual",
      });
      return new Response(answer.body, { status: answer.status, headers: answer.headers });
    } catch (error) {
      console.error(`kind broker front: ${request.method} ${url.pathname}: ${String(error)}`);
      return new Response("the broker did not answer", { status: 502 });
    }
  },
});
console.log(`kind broker front: serving https on ${port} in front of ${upstream}`);
