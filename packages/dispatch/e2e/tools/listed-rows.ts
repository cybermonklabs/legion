import { fileURLToPath } from "node:url";
import {
  type ListedRow,
  type Listing,
  outOfDefaultProjectNames,
  rowsOfListing,
} from "../configurations";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const listingTimeout = 360_000;

async function listing(extra: readonly string[]): Promise<Listing> {
  const argv = ["bunx", "playwright", "test", "--config", "e2e/playwright.config.ts", ...extra];
  const child = Bun.spawn([...argv, "--list", "--reporter=json"], {
    cwd: dispatchPackage,
    env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
    stderr: "pipe",
    stdout: "pipe",
    timeout: listingTimeout,
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  const command = ["playwright test --list", ...extra].join(" ");
  if (code !== 0) throw new Error(`${command} exited ${code}:\n${stderr}\n${stdout}`);
  const found = JSON.parse(stdout) as Listing & { errors?: readonly { message?: string }[] };
  if (found.errors !== undefined && found.errors.length > 0) {
    const messages = found.errors.map(({ message }) => message).join("\n");
    throw new Error(`${command} reported ${found.errors.length} errors:\n${messages}`);
  }
  return found;
}

export async function listedRows(): Promise<ListedRow[]> {
  const listings = await Promise.all([
    listing([]),
    listing(outOfDefaultProjectNames.map((project) => `--project=${project}`)),
  ]);
  return listings.flatMap(rowsOfListing);
}
