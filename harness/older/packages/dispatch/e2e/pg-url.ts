export class DatabaseUrlRefused extends Error {}

export function splitDatabaseUrl(url: string): { url: string; password: string | undefined } {
  const scheme = /^postgres(ql)?:\/\//.exec(url)?.[0];
  if (scheme === undefined) refuse("it is not a postgres:// or postgresql:// URL");
  const rest = url.slice(scheme.length);
  const beforeQuery = rest.split("?", 1)[0];
  const slash = beforeQuery.indexOf("/");
  if (slash !== -1 && beforeQuery.slice(slash + 1).includes("@")) {
    refuse("an @ sits between the first / and the ?");
  }
  let password: string | undefined;
  let user = "";
  let location = rest;
  if (rest.split("/", 1)[0].includes("@")) {
    const at = rest.indexOf("@");
    const credentials = rest.slice(0, at);
    location = rest.slice(at + 1);
    user = `${credentials}@`;
    const colon = credentials.indexOf(":");
    const query = credentials.indexOf("?");
    if (
      query !== -1 &&
      (credentials.slice(0, colon === -1 ? undefined : colon).includes("?") ||
        /[=&]/.test(credentials.slice(query + 1)))
    ) {
      refuse("a raw ? before @ makes the user information ambiguous; encode it as %3F");
    }
    if (colon !== -1 && colon < credentials.length - 1) {
      if (
        credentials
          .slice(colon + 1)
          .replace(/^ +| +$/g, "")
          .includes(" ")
      ) {
        refuse("its password holds an interior raw space; encode it as %20");
      }
      password = decode(credentials.slice(colon + 1), "its password");
      user = `${credentials.slice(0, colon)}@`;
    }
  }
  if (location.split(/[/?]/, 1)[0].includes("@")) refuse("a host holds a raw @");
  let tail = pastHosts(location);
  if (tail.startsWith("/")) tail = tail.includes("?") ? tail.slice(tail.indexOf("?")) : "";
  const head = location.slice(0, location.length - tail.length);
  const kept: string[] = [];
  let removed = false;
  let service = false;
  for (const param of tail === "" ? [] : tail.slice(1).split("&")) {
    const equals = param.indexOf("=");
    const key = equals === -1 ? "" : (percentDecoded(param.slice(0, equals)) ?? "");
    if (key === "service") service = true;
    if (key === "sslpassword") refuse("sslpassword cannot be passed separately from the URL");
    if (key === "password") {
      const value = param.slice(equals + 1);
      if (value.includes("=")) {
        refuse("its query string's password holds a raw =; encode it as %3D");
      }
      if (value.replace(/^ +| +$/g, "").includes(" ")) {
        refuse("its query string's password holds an interior raw space; encode it as %20");
      }
      password = decode(value, "its query string's password");
      removed = true;
    } else {
      kept.push(param);
    }
  }
  if (password !== undefined && service) {
    refuse("a URL password and a service cannot be used together");
  }
  if (removed) {
    if (tail.startsWith("?&") || tail.includes("&&")) {
      refuse("its query string holds an empty parameter");
    }
    tail = kept.length === 0 ? "" : `?${kept.join("&")}`;
  }
  const bare = `${user}${head}${tail}`;
  if (user === "" && bare.split("/", 1)[0].includes("@")) {
    refuse("removing its password changes its authority");
  }
  return { url: `${scheme}${bare}`, password };
}

function pastHosts(location: string): string {
  let tail = location;
  for (;;) {
    if (tail.startsWith("[")) {
      const close = tail.indexOf("]");
      if (close === -1) refuse("a host's [ has no ]");
      tail = tail.slice(close + 1);
    } else {
      tail = tail.replace(/^[^:/?,]*/, "");
    }
    if (tail.startsWith(":")) tail = tail.slice(1).replace(/^[^/?,]*/, "");
    if (!tail.startsWith(",")) break;
    tail = tail.slice(1);
  }
  if (tail !== "" && !tail.startsWith("/") && !tail.startsWith("?")) {
    refuse("a host's ] is followed by something other than :, /, ? or ,");
  }
  return tail;
}

export type DatabaseAddress =
  | { readonly path: string }
  | { readonly host: string; readonly port: number };

const addressParams = ["host", "port"];
const otherParams = [
  "application_name",
  "channel_binding",
  "client_encoding",
  "connect_timeout",
  "dbname",
  "options",
  "password",
  "sslcert",
  "sslkey",
  "sslmode",
  "sslrootcert",
  "target_session_attrs",
  "user",
];
const knownParams = [...addressParams, ...otherParams];

export function databaseAddress(url: string): DatabaseAddress {
  const parts = partsOf(url);
  const hosts = parts.hosts === "" ? [] : parts.hosts.split(",").map(hostAndPort);
  let host = decode(hosts.map((entry) => entry.host).join(","), "its host");
  let port = decode(hosts.map((entry) => entry.port).join(","), "its port");
  for (const param of parts.params ?? []) {
    if (param === "") continue;
    const name = paramName(param);
    if (!knownParams.includes(name)) {
      refuse(`its query string holds a key other than ${knownParams.join(", ")}`);
    }
    if (!addressParams.includes(name)) continue;
    const value = decode(param.slice(param.indexOf("=") + 1), `its query string's ${name}`);
    if (name === "host") host = value;
    else port = value;
  }
  if (host === "") refuse("it names no host, in its hosts or in a host= of its query string");
  if (host.includes(",") || port.includes(",")) refuse("it names more than one host");
  const number = port === "" ? 5432 : /^[0-9]+$/.test(port) ? Number(port) : 0;
  if (number < 1 || number > 65535) refuse("its port is no number from 1 to 65535");
  return host.startsWith("/") ? { path: `${host}/.s.PGSQL.${number}` } : { host, port: number };
}

export function withDatabase(url: string, name: string): string {
  if (name === "") {
    throw new Error("withDatabase needs a database name: libpq reads an empty one as the user's");
  }
  const parts = partsOf(url);
  return written({ ...parts, database: encodeURIComponent(name) }, without(parts.params, "dbname"));
}

export function withTcpAddress(url: string, host: string, port: number): string {
  if (!/^[0-9A-Za-z.:-]+$/.test(host)) {
    throw new Error("withTcpAddress needs an IP address or a host name");
  }
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error("withTcpAddress needs a port from 1 to 65535");
  }
  const parts = partsOf(url);
  const address = `${host.includes(":") ? `[${host}]` : host}:${port}`;
  return written({ ...parts, hosts: address }, without(parts.params, "host", "hostaddr", "port"));
}

interface UrlParts {
  readonly scheme: string;
  readonly credentials: string;
  readonly hosts: string;
  readonly database: string | undefined;
  readonly params: readonly string[] | undefined;
}

function partsOf(url: string): UrlParts {
  splitDatabaseUrl(url);
  const scheme = /^postgres(ql)?:\/\//.exec(url)?.[0] ?? "";
  const rest = url.slice(scheme.length);
  const credentials = rest.split("/", 1)[0].includes("@")
    ? rest.slice(0, rest.indexOf("@") + 1)
    : "";
  const location = rest.slice(credentials.length);
  const tail = pastHosts(location);
  const query = tail.indexOf("?");
  return {
    scheme,
    credentials,
    hosts: location.slice(0, location.length - tail.length),
    database: tail.startsWith("/") ? tail.slice(1, query === -1 ? undefined : query) : undefined,
    params: query === -1 ? undefined : tail.slice(query + 1).split("&"),
  };
}

function written(parts: UrlParts, query: string): string {
  const database = parts.database === undefined ? "" : `/${parts.database}`;
  return `${parts.scheme}${parts.credentials}${parts.hosts}${database}${query}`;
}

function without(params: readonly string[] | undefined, ...names: readonly string[]): string {
  if (params === undefined) return "";
  const kept = params.filter((param) => !names.includes(paramName(param)));
  if (kept.length === params.length) return `?${params.join("&")}`;
  return kept.length === 0 ? "" : `?${kept.join("&")}`;
}

function paramName(param: string): string {
  const equals = param.indexOf("=");
  return equals === -1 ? "" : (percentDecoded(param.slice(0, equals)) ?? "");
}

function hostAndPort(entry: string): { host: string; port: string } {
  const close = entry.startsWith("[") ? entry.indexOf("]") : -1;
  const colon = entry.indexOf(":", close + 1);
  const host = colon === -1 ? entry : entry.slice(0, colon);
  return {
    host: close === -1 ? host : host.slice(1, close),
    port: colon === -1 ? "" : entry.slice(colon + 1),
  };
}

const malformed = /%(?![0-9A-Fa-f]{2})|%00/;

function decode(text: string, what: string): string {
  if (malformed.test(text)) refuse(`${what} holds a % that starts no %XX escape, or %00`);
  const decoded = percentDecoded(text);
  if (decoded === undefined) refuse(`${what} decodes to bytes that are not UTF-8`);
  return decoded;
}

function percentDecoded(text: string): string | undefined {
  try {
    return decodeURIComponent(text.replace(/^ +| +$/g, ""));
  } catch {
    return undefined;
  }
}

function refuse(fault: string): never {
  throw new DatabaseUrlRefused(`refused a Postgres URL: ${fault} (the URL is not printed)`);
}
