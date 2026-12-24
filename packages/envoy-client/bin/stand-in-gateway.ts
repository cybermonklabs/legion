import { messageFor } from "../src/errors";
import { parseStandInArguments, type StandInOptions, standInAnswer } from "../src/stand-in-gateway";

let options: StandInOptions;
try {
  options = parseStandInArguments(Bun.argv.slice(2));
} catch (error) {
  console.error(`stand-in-gateway: ${messageFor(error)}`);
  process.exit(2);
}
const server = Bun.serve({
  port: options.port,
  hostname: "127.0.0.1",
  fetch(request) {
    const url = new URL(request.url);
    console.error(`${request.method} ${url.pathname}${url.search}`);
    return standInAnswer(options.status, options.body);
  },
});
console.log(`listening http://127.0.0.1:${server.port}`);
