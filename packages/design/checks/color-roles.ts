import { themeTokenDeclarations } from "./built-css-tokens";

const TOKEN_PREFIX = "--color-";

export function colorRoles(themeCss: string): string[] {
  const roles = themeTokenDeclarations(themeCss).map(({ property }) =>
    property.slice(TOKEN_PREFIX.length)
  );
  return [...new Set(roles)];
}

export function rolesReadIn(source: string, roles: readonly string[]): string[] {
  const longestFirst = [...roles].sort((a, b) => b.length - a.length).join("|");
  const read = source.matchAll(new RegExp(`(?<!data[\\w-]*)-(${longestFirst})(?![\\w-])`, "g"));
  return [...new Set([...read].flatMap(([, role]) => role ?? []))];
}
