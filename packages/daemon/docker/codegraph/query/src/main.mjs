#!/usr/bin/env node
// codegraph-query: the hosted CodeGraph query service for pushed code (INFRA-6812).
//   codegraph-query serve       the service (settings: config.mjs)
//   codegraph-query build-job   the program of a build Job (buildjob.mjs)
//   codegraph-query ask ...     a small client (ask.mjs)
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { ask } from "./ask.mjs";
import { buildJob } from "./buildjob.mjs";
import { loadSettings } from "./config.mjs";
import { createLogger } from "./log.mjs";
import { createService } from "./server.mjs";

const HELP = `codegraph-query: CodeGraph read actions about pushed code of listed repositories, from a full stock index of
exactly the commit each answer names.

  codegraph-query serve       run the service (environment: CODEGRAPH_QUERY_*, see src/config.mjs)
  codegraph-query build-job   build, seal and upload one commit's index (inside a build Job)
  codegraph-query ask --repo <owner/name> [--ref <ref>] [--url <service>] [--wait <seconds>] -- <argv...>
                              ask the service with your own GitHub credential (git credential fill)
  codegraph-query help        this text
`;

// The server reads build.token.source only as it starts (config.mjs), and the ConfigMap can change after that, so
// the server writes the value it loaded to .build.token.source beside the .code.sha256 that the server Job writes where
// it unpacks this code (/opt/codegraph-query); deploy.sh reads both there. Best effort, and only there: a checkout has
// no .code.sha256.
function reportBuildTokenSource(value) {
  const dir = fileURLToPath(new URL("..", import.meta.url));
  if (!fs.existsSync(path.join(dir, ".code.sha256"))) return;
  const tmp = path.join(dir, `.build.token.source.${process.pid}`);
  try {
    fs.writeFileSync(tmp, `${value}\n`);
    fs.renameSync(tmp, path.join(dir, ".build.token.source"));
  } catch {
    createLogger()({ event: "startup", state: "token-source-unreported" });
  }
}

async function serve() {
  const settings = loadSettings(process.env);
  const service = createService(settings);
  reportBuildTokenSource(settings.buildTokenSource);
  let stopping = false;
  const stop = async () => {
    if (stopping) return;
    stopping = true;
    try {
      await service.stop();
    } finally {
      process.exit(0);
    }
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
  await service.start();
}

const [command, ...rest] = process.argv.slice(2);
switch (command) {
  case "serve":
    await serve();
    break;
  case "build-job":
    process.exitCode = await buildJob(process.env);
    break;
  case "ask":
    process.exitCode = await ask(rest, process.env);
    break;
  case "help":
  case "--help":
  case "-h":
    process.stdout.write(HELP);
    break;
  default:
    process.stderr.write(HELP);
    process.exitCode = 2;
}
