import { readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"

export interface UnresolvedNames {
  readonly preload: string
  readonly asked: () => Promise<string[]>
}

export async function unresolvedNames(directory: string): Promise<UnresolvedNames> {
  const log = join(directory, "unresolved-names.log")
  const preload = join(directory, "unresolved-names.preload.ts")
  await writeFile(log, "")
  await writeFile(
    preload,
    [
      `import { appendFileSync } from "node:fs"`,
      `const real = globalThis.fetch`,
      `const unresolved = async (input: string | URL | Request, init?: RequestInit) => {`,
      `  const { hostname } = new URL(input instanceof Request ? input.url : String(input))`,
      `  if (!hostname.endsWith(".invalid")) return await real(input, init)`,
      `  appendFileSync(${JSON.stringify(log)}, \`\${hostname}\\n\`)`,
      `  throw Object.assign(new TypeError(\`getaddrinfo ENOTFOUND \${hostname}\`), {`,
      `    code: "ENOTFOUND",`,
      `    syscall: "getaddrinfo",`,
      `    hostname,`,
      `    errno: 4,`,
      `  })`,
      `}`,
      `globalThis.fetch = Object.assign(unresolved, { preconnect: real.preconnect }) as typeof fetch`,
      "",
    ].join("\n"),
  )
  return {
    preload,
    asked: async () => (await readFile(log, "utf8")).split("\n").filter((name) => name !== ""),
  }
}
