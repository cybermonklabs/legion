export interface Serving<Entry> {
  port: number;
  seen: Entry[];
}

export async function serveFakeHost<Config, Entry>(
  start: (config: Config) => Serving<Entry> | Promise<Serving<Entry>>
): Promise<never> {
  let fake: Promise<Serving<Entry>> | undefined;
  const control = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    routes: {
      "/": {
        async POST(request) {
          const config = (await request.json()) as Config;
          if (fake !== undefined) {
            return Response.json({ code: "ALREADY_STARTED" }, { status: 409 });
          }
          fake = Promise.resolve(start(config));
          return Response.json({ port: (await fake).port });
        },
      },
      "/seen": {
        async GET() {
          return fake === undefined
            ? Response.json({ code: "NOT_STARTED" }, { status: 404 })
            : Response.json((await fake).seen);
        },
      },
    },
  });
  console.log(control.port);
  await Bun.stdin.text();
  process.exit(0);
}
