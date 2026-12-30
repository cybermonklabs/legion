import { readFileSync } from "node:fs";

export function readAppStyles(): string {
  const theme = new URL(import.meta.resolve("@legion/design/theme.css"));
  const app = new URL("../styles.css", import.meta.url);
  return `${readFileSync(theme, "utf8")}\n${readFileSync(app, "utf8")}`;
}
