// The split of a Postgres URL that e2e/psql.ts gives psql: the URL without its password as psql's
// argument, and the password for psql's environment (PGPASSWORD). It imports nothing, so
// e2e/psql.ts stays a module any other can import statically. The same rules are the shell's
// packages/envoy/scripts/lib/pg-url.sh, the Python scripts/search-measure/pg.py and the Go
// packages/envoy/pgdsn's WithoutPassword.
//
// The same reading also answers where a URL reaches Postgres (`databaseAddress`, which
// e2e/pg-notify-relay.ts connects to) and writes the URL with another database (`withDatabase`,
// e2e/iap-pair.ts) or another TCP address (`withTcpAddress`, e2e/run-server.sh). Those three have
// no shell or Python twin. Each refuses every URL the split refuses, with the split's own fault.

/** A URL this module will not read. Its message names the fault and nothing of the URL. */
export class DatabaseUrlRefused extends Error {}

/** `url` without its password, and the password decoded (`undefined` when it holds none), split as
 *  libpq splits a URL (fe-connect.c, conninfo_uri_parse_options), so the password taken out is
 *  the one psql would have read:
 *  - the credentials run to the first `@` before the first `/`, and the password is what follows
 *    their first `:`; libpq reads an empty one as none;
 *  - a `password=` in the query string, its name percent-decoded, is a password too: it is taken
 *    out with its `&`, and the last one wins, as in libpq;
 *  - the password is percent-decoded as libpq decodes it, `%XX` being the byte XX;
 *  - every other character of the URL is kept as it is, and a URL with no password is kept whole.
 *  It throws `DatabaseUrlRefused` for what libpq refuses in a password (a `%` that starts no `%XX`
 *  escape, and `%00`), for a password whose bytes are not UTF-8 (no environment value can carry
 *  them), for a host in `[ ]` libpq cannot read, for a raw `@` in the hosts (the text past a
 *  password's raw `@`, which libpq would print in its host error), for an `@` between the first
 *  `/` and the `?` (a password's raw `/`, which leaves libpq no credentials, so it reads the user as
 *  the host and the password's head as the port, and prints that), and for anything but a
 *  `postgres://` or `postgresql://` URL, since a key=value string can hold a password this does
 *  not take out. */
export function splitDatabaseUrl(url: string): { url: string; password: string | undefined } {
  const scheme = /^postgres(ql)?:\/\//.exec(url)?.[0];
  if (scheme === undefined) refuse("it is not a postgres:// or postgresql:// URL");
  const rest = url.slice(scheme.length);
  // An `@` between the first `/` and the `?` is a password's raw `/`: libpq's credentials run only
  // to the first `/`, so it would read the user as a host, the password's head as a port, and
  // print it.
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
    if (colon !== -1 && colon < credentials.length - 1) {
      password = decode(credentials.slice(colon + 1), "its password");
      user = `${credentials.slice(0, colon)}@`;
    }
  }
  // libpq takes the credentials to the first `@` and reads a second one as part of a host, whose
  // error then prints it: a password's `@` that is not written `%40` leaves its tail there.
  if (location.split(/[/?]/, 1)[0].includes("@")) refuse("a host holds a raw @");
  // The query string starts at the first `?` past the hosts (`pastHosts`), and the database runs
  // to a `?`.
  let tail = pastHosts(location);
  if (tail.startsWith("/")) tail = tail.includes("?") ? tail.slice(tail.indexOf("?")) : "";
  const head = location.slice(0, location.length - tail.length);
  const kept: string[] = [];
  let removed = false;
  for (const param of tail === "" ? [] : tail.slice(1).split("&")) {
    const equals = param.indexOf("=");
    const key = equals === -1 ? "" : param.slice(0, equals);
    if (percentDecoded(key) === "password") {
      password = decode(param.slice(equals + 1), "its query string's password");
      removed = true;
    } else {
      kept.push(param);
    }
  }
  if (removed) tail = kept.length === 0 ? "" : `?${kept.join("&")}`;
  return { url: `${scheme}${user}${head}${tail}`, password };
}

/** What follows the hosts at the start of `location`, a URL past its credentials, read as libpq
 *  reads them: a host in `[ ]` runs to its `]`, every other host and each port to a `:`, `/`, `?`
 *  or the `,` before the next host. What is left is empty, or starts at the `/` before the
 *  database or at the `?` of the query string. `tail` is what is left past each step. */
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

/** Where a URL reaches Postgres, in the shape node:net's `connect` takes: the path of a unix
 *  socket, or a TCP host and port. */
export type DatabaseAddress =
  | { readonly path: string }
  | { readonly host: string; readonly port: number };

/** Where `url` reaches Postgres, read as libpq and pgx read it, so a connection made here reaches
 *  the server either of them would:
 *  - the host and the port are those of the URL's hosts, each percent-decoded, unless a `host=`
 *    or a `port=` of the query string names another, which wins, the last one where several do;
 *  - a host that starts with `/` is the directory of a unix socket, `.s.PGSQL.<port>` in it. That
 *    is how `socketUrl` (e2e/harness-postgres.ts) names a stack's Postgres: no host in the hosts,
 *    and the directory as the query string's `host`;
 *  - a URL that names no port names 5432.
 *  Beside what the split refuses, it refuses a URL that names no host, where libpq and pgx each
 *  pick a default of their own; one that names more than one, since one connection reaches one;
 *  one with a `hostaddr=`, which libpq connects to in place of the host and pgx does not read;
 *  and a port that is no number from 1 to 65535. */
export function databaseAddress(url: string): DatabaseAddress {
  const parts = partsOf(url);
  const hosts = parts.hosts === "" ? [] : parts.hosts.split(",").map(hostAndPort);
  // libpq joins the hosts of a list, and their ports, each with a `,`, and decodes the joined
  // text, so a `,` written `%2C` separates two hosts as a raw one does.
  let host = decode(hosts.map((entry) => entry.host).join(","), "its host");
  let port = decode(hosts.map((entry) => entry.port).join(","), "its port");
  let hostaddr = "";
  for (const param of parts.params ?? []) {
    const name = paramName(param);
    if (name !== "host" && name !== "port" && name !== "hostaddr") continue;
    const value = decode(param.slice(param.indexOf("=") + 1), `its query string's ${name}`);
    if (name === "host") host = value;
    else if (name === "port") port = value;
    else hostaddr = value;
  }
  if (hostaddr !== "") {
    refuse(
      "it names a hostaddr, which libpq connects to in place of its host and pgx does not read"
    );
  }
  if (host === "") refuse("it names no host, in its hosts or in a host= of its query string");
  if (host.includes(",") || port.includes(",")) refuse("it names more than one host");
  const number = port === "" ? 5432 : /^[0-9]+$/.test(port) ? Number(port) : 0;
  if (number < 1 || number > 65535) refuse("its port is no number from 1 to 65535");
  return host.startsWith("/") ? { path: `${host}/.s.PGSQL.${number}` } : { host, port: number };
}

/** `url` naming the database `name`, percent-encoded so libpq and pgx read exactly `name`, with
 *  everything else as written: the credentials, the hosts, and every query parameter but a
 *  `dbname=`, which libpq and pgx both read in place of the path, and which goes. It refuses what
 *  the split refuses, and throws for an empty `name`, which libpq reads as the user's own
 *  database. */
export function withDatabase(url: string, name: string): string {
  if (name === "") {
    throw new Error("withDatabase needs a database name: libpq reads an empty one as the user's");
  }
  const parts = partsOf(url);
  return written({ ...parts, database: encodeURIComponent(name) }, without(parts.params, "dbname"));
}

/** `url` reaching Postgres over TCP at `host`, an IP address or a host name, and `port`: both in
 *  its hosts, in place of every host it names, and no `host=`, `hostaddr=` or `port=` left in its
 *  query string, each of which libpq or pgx reads in place of the hosts. Everything else stays as
 *  written: the credentials, the database and every other query parameter. It refuses what the
 *  split refuses, and throws for a host or a port no URL can carry as written. */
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

/** A URL cut where libpq cuts it, each part as written. */
interface UrlParts {
  /** `postgres://` or `postgresql://`. */
  readonly scheme: string;
  /** The user and the password with the `@` that ends them, or "" where the URL names neither. */
  readonly credentials: string;
  /** The hosts and their ports, "" where the URL names none. */
  readonly hosts: string;
  /** The database, undefined where no `/` follows the hosts. */
  readonly database: string | undefined;
  /** The query string's parameters as its `&` separates them, undefined where it has no `?`. */
  readonly params: readonly string[] | undefined;
}

/** `url` cut into its parts. The split runs first, for its refusals alone, so a URL is refused
 *  here exactly where the split refuses it and with the same fault; past it, no cut can fail. */
function partsOf(url: string): UrlParts {
  splitDatabaseUrl(url);
  const scheme = /^postgres(ql)?:\/\//.exec(url)?.[0] ?? "";
  const rest = url.slice(scheme.length);
  // The split's own cut: the credentials run to the first `@` before the first `/`.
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

/** The URL of `parts` with the query string `query`: "" for none, else from its `?` on. */
function written(parts: UrlParts, query: string): string {
  const database = parts.database === undefined ? "" : `/${parts.database}`;
  return `${parts.scheme}${parts.credentials}${parts.hosts}${database}${query}`;
}

/** The query string of `params` less each parameter `names` names: as written where it loses
 *  none, and no query string at all where it loses every one. */
function without(params: readonly string[] | undefined, ...names: readonly string[]): string {
  if (params === undefined) return "";
  const kept = params.filter((param) => !names.includes(paramName(param)));
  if (kept.length === params.length) return `?${params.join("&")}`;
  return kept.length === 0 ? "" : `?${kept.join("&")}`;
}

/** The name of a query parameter, percent-decoded as libpq decodes it and as the split reads a
 *  `password=`: "" for a parameter with no `=`, or a name that decodes to no text. */
function paramName(param: string): string {
  const equals = param.indexOf("=");
  return equals === -1 ? "" : (percentDecoded(param.slice(0, equals)) ?? "");
}

/** One entry of a URL's hosts, `host`, `host:port`, `[address]` or `[address]:port`, as its host
 *  and its port ("" for none), both as written. */
function hostAndPort(entry: string): { host: string; port: string } {
  const close = entry.startsWith("[") ? entry.indexOf("]") : -1;
  const colon = entry.indexOf(":", close + 1);
  const host = colon === -1 ? entry : entry.slice(0, colon);
  return {
    host: close === -1 ? host : host.slice(1, close),
    port: colon === -1 ? "" : entry.slice(colon + 1),
  };
}

/** A `%` that starts no `%XX` escape, or `%00`: libpq refuses both. */
const malformed = /%(?![0-9A-Fa-f]{2})|%00/;

/** `text` percent-decoded as libpq decodes it, which must be UTF-8 to reach an environment. */
function decode(text: string, what: string): string {
  if (malformed.test(text)) refuse(`${what} holds a % that starts no %XX escape, or %00`);
  const decoded = percentDecoded(text);
  if (decoded === undefined) refuse(`${what} decodes to bytes that are not UTF-8`);
  return decoded;
}

/** `text` with each `%XX` the byte XX, read as UTF-8 with every byte kept (a leading byte-order
 *  mark too, as libpq keeps it), or `undefined` for a `%` that starts no escape or bytes that are
 *  not UTF-8. */
function percentDecoded(text: string): string | undefined {
  try {
    return decodeURIComponent(text);
  } catch {
    return undefined;
  }
}

function refuse(fault: string): never {
  throw new DatabaseUrlRefused(`refused a Postgres URL: ${fault} (the URL is not printed)`);
}
