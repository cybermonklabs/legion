/** A GitHub Actions workflow command, as a step prints it for the runner to read:
 *  `::<command> <name>=<value>,...::<message>`, each part escaped as the runner unescapes it.
 *  The CLIs e2e/tools/unit-repeat.ts and e2e/tools/leg-rows.ts print their annotations through it.
 *  It imports nothing, so a Bazel target that runs one of them holds this file and no install. */

/** GitHub's escaping of a workflow command's message. */
function escapeData(text: string): string {
  return text.replaceAll("%", "%25").replaceAll("\r", "%0D").replaceAll("\n", "%0A");
}

/** GitHub's escaping of a workflow command's property. */
function escapeProperty(text: string): string {
  return escapeData(text).replaceAll(":", "%3A").replaceAll(",", "%2C");
}

export function workflowCommand(
  command: "error" | "notice",
  properties: Readonly<Record<string, string>>,
  message: string
): string {
  const list = Object.entries(properties)
    .map(([name, value]) => `${name}=${escapeProperty(value)}`)
    .join(",");
  return `::${command} ${list}::${escapeData(message)}`;
}
