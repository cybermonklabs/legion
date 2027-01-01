#!/usr/bin/env bun
import { inline, writePage } from "./lib/markdown.ts";
import { capitalized, REQUIRED, readTable } from "./lib/reference.ts";

interface Setting {
  name: string;
  file: string | null;
  default: string | null;
  required: string;
  description: string;
}

function readSettings(): Setting[] {
  return readTable("envoy-dispatch", ["settings"], "settings", [
    "name",
    "required",
    "description",
  ]).map((setting) => {
    for (const field of ["file", "default"]) {
      if (setting[field] !== null && typeof setting[field] !== "string") {
        throw new Error(`setting ${setting.name} has a ${field} that is neither text nor null`);
      }
    }
    if (!REQUIRED.test(setting.required as string)) {
      throw new Error(`setting ${setting.name} has required ${JSON.stringify(setting.required)}`);
    }
    return setting as unknown as Setting;
  });
}

function render(settings: Setting[]): string {
  const lines = [
    `Dispatch's server, \`envoy-dispatch\`, and its subcommands take the ${settings.length} Dispatch settings below from the environment. \`envoy-dispatch settings\` prints the same table from the binary you run.`,
    "",
    "For Google domain sign-in, see [what happens when Google refuses a person's refresh](/legion/dispatch/running-dispatch/#when-google-refuses-a-persons-refresh), [how Dispatch checks the domain at startup](/legion/dispatch/running-dispatch/#checking-the-domain-at-deploy-time), and [how the broker checks whether Dispatch holds a person's credentials](/legion/broker/operate/#how-the-broker-reads-whether-dispatch-holds-a-persons-credentials).",
    "",
    "The libraries Dispatch is built on read a few more variables for themselves, outside this table: `HOME` (where the data directory, `~/.local/share/dispatch`, is, and the user `envoy.json` when `XDG_CONFIG_HOME` is unset or empty), libpq's `PG*` variables (connection parameters `DATABASE_URL` leaves out), `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` (outbound HTTP), `SSL_CERT_FILE` and `SSL_CERT_DIR` (the certificates Dispatch trusts), and the Go runtime's `GO*` variables and `TZ`.",
    "",
    "A setting with a file form can name a file that holds its value instead. When Dispatch reads that setting, the file's trimmed contents win over the variable, and a file that cannot be read, or holds nothing, refuses startup.",
    "",
    "A file setting, each setting with a file form in both of its forms and each setting whose name ends in `_FILE`, set to nothing but whitespace refuses startup, `<NAME> is set but empty`, whether or not the mode in use reads it: leave a setting out of the environment to leave it unset.",
    "",
    'When Dispatch reads an integer setting, it accepts decimal digits alone within the setting\'s bounds, with whitespace at either end ignored. An empty value is unset, except for `DISPATCH_LISTEN_FD` and the eight `DISPATCH_POOL_SIZE_*` settings, which refuse it. A sign, a point or any other character refuses startup, `NAME="<value>" (expected <what the setting takes>)`. `DISPATCH_APP_ID` is checked only when `DISPATCH_APP_CLIENT_ID` is set.',
    "",
    "`envoy.json` is read from two files: the user file, `legion/envoy.json` under `XDG_CONFIG_HOME` (`~/.config` when that is unset or empty; a path that is not absolute refuses startup), and the checkout's file, `.envoy/envoy.json` in the directory Dispatch starts in, whose `dispatch` section is the only one Dispatch reads there: an `envoy` section in it refuses startup, naming it and the user file it belongs in (the agents' clients ignore it with a notice instead), and a `.envoy` that is a plain file counts as no checkout file. Where both set a `dispatch` key, the checkout's file wins, and `DISPATCH_SERVER_URL` and `NATS_URLS` win over both. Dispatch reads `envoy.natsUrls` whatever `envoy.enabled` says, since `enabled` switches a session's Envoy, not the server's. The OpenCode-era files are not read. A user file still at `~/.config/opencode/envoy.json`, with none at `~/.config/legion/envoy.json` and `XDG_CONFIG_HOME` unset, empty or `~/.config`, refuses startup, naming the old path, whatever `DISPATCH_SERVER_URL` and `NATS_URLS` say; a checkout's `.opencode/envoy.json`, while the checkout has no `.envoy/envoy.json`, is one WARNING at start naming it. Where both paths are on one filesystem, the `fix` of that ERROR or WARNING line is the `mkdir -p … && mv …` command that moves the file, and `jq -r .fix` prints it as it runs; across filesystems the log line names both paths and says to move the file on the machine that owns it. A file that carries a top-level `natsUrls` is refused, naming `envoy.natsUrls`; a JSON `null` at the top level, as a section or as any key's value is refused, naming the key; and JSON that does not parse is refused naming the file, the line and the column, never the text it stopped at. These refusals stop every start, `DISPATCH_NATS_DISABLED` set or not.",
    "",
    "The file's top-level sections are each a different reader's. `dispatch` (`enabled`, `serverUrl`, `token`) configures Dispatch itself and every agent's `dispatch` command. `envoy` (`enabled`, `url`, `natsUrls`, `nativeNatsUrls`, `token`, `natsSeed`, `natsAuth`, `inbound`) configures the Envoy listener an agent's session connects to, and Dispatch reads `envoy.natsUrls` alone. `askNudge` (`enabled`) switches the Oh My Pi plugin's run-end self-check: `{\"askNudge\":{\"enabled\":false}}` in the session's own user file turns it off, and an `askNudge` section in a checkout's file is read by nothing, which the session says at start. Dispatch's server reads no `askNudge` key, and no reader reads any other top-level section.",
    "",
  ];
  for (const setting of settings) {
    lines.push(`## \`${setting.name}\``, "", inline(setting.description), "");
    lines.push(`- **Required:** ${capitalized(setting.required)}`);
    if (setting.default !== null) {
      lines.push(`- **When unset:** ${capitalized(setting.default)}`);
    }
    if (setting.file !== null) {
      lines.push(`- **File form:** \`${setting.file}\``);
    }
    lines.push("");
  }
  return lines.join("\n");
}

writePage({
  path: "dispatch/reference/configuration.md",
  title: "Configuration",
  description:
    "Every Dispatch setting: what it does, whether it is required, and what it means when unset.",
  sources: ["packages/envoy/cmd/dispatch"],
  body: () => render(readSettings()),
});
