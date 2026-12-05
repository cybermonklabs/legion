/**
 * How Dispatch reads a GitHub repository a person writes, `owner/name`: the rule of the server's
 * `refs.ParseGitHubRepo` (`packages/envoy/internal/dispatch/refs/external_ref.go`, with
 * `SplitGitHubRepo` and `gitHubName` in `repos.go`), written once here for every client that
 * checks a repository before it sends one, so the rule refuses every name the server refuses, and
 * takes every name the server takes but the few it reads more loosely (named below). The server
 * trims the space around a value (`strings.TrimSpace`) before it reads it. Of Dispatch's boxes,
 * RepoControl's, ProjectsSection's default-repository cell and the deploy sources' repository boxes
 * of `features/project/DeliverySettingsSection.tsx` trim what is typed (`.trim()`) before they
 * check it, and the repository box of ArchitectureSourcesSection is held by its `pattern`
 * attribute alone, which a browser checks against the value as typed. So the rule reads a value
 * trimmed or as typed, and refuses a space left at either end.
 *
 * The rule: the whole value is an owner, one `/` and a name. The owner is a letter or digit and
 * then up to 38 letters, digits, hyphens and underscores, which is how GitHub serves logins and
 * looser than its sign-up form. The name is held in the form the server stores it, in lower case
 * with one trailing `.git`, of any letter case, trimmed: that form is 1 to 100 letters, digits,
 * `.`, `-` and `_`, is not `.` or `..`, and is neither empty, `.` nor `..` once one more trailing
 * `.git` is trimmed, as the server's `SplitGitHubRepo` holds that form.
 *
 * The server reads two kinds of value more loosely than this rule: a half with a space at either
 * end that its pattern does not refuse, such as a vertical tab or U+00A0, which `ExternalRepo`
 * trims away, and a non-ASCII letter that Go lower-cases to an ASCII one, such as the Kelvin sign.
 * A box held by its `pattern` alone refuses both. A box that trims what is typed (RepoControl's
 * list and box, ProjectsSection's default-repository cell, DeliverySettingsSection's deploy
 * sources' boxes) refuses a Kelvin sign wherever it stands, and such a space at a half's inner
 * edge. At the value's ends it removes what JavaScript's `trim()` removes, then checks the rest
 * and sends it where the rule takes it.
 * `trim()` and Go's `strings.TrimSpace`, which the server reads a value through, remove the same
 * characters but two: U+0085, which only Go removes, so a box that trims refuses `owner/name`
 * with U+0085 at an end, which the server takes; and U+FEFF, which only `trim()` removes, so it
 * sends `owner/name` for `owner/name` with U+FEFF at an end, a value the server refuses as typed.
 *
 * `GITHUB_REPOSITORY_NAMES` holds the rule to the server's: its JSON copy,
 * `packages/envoy/internal/dispatch/refs/testdata/github-repository-names.json`, is generated from
 * the table and never edited by hand, and the Go test `TestSharedRepositoryNameTable`
 * (`packages/envoy/internal/dispatch/refs/github_repository_names_test.go`) puts every row
 * through `ParseGitHubRepo`, while `github-repository-names.test.ts` holds the copy equal to the
 * table. Regenerate the copy from `packages/contracts` after a change to a row:
 *
 *     bun -e 'import {GITHUB_REPOSITORY_NAMES as t} from "@legion/contracts";
 *             console.log(JSON.stringify(t, null, 2))' \
 *       > ../envoy/internal/dispatch/refs/testdata/github-repository-names.json
 */

/** A repository's two halves as the server stores and answers them: the owner in lower case, and
 *  the name in lower case with one trailing `.git` trimmed. */
export interface GitHubRepository {
  readonly owner: string;
  readonly name: string;
}

/** One row of `GITHUB_REPOSITORY_NAMES`: a value passed to the rule as it is, untrimmed, and the
 *  repository `refs.ParseGitHubRepo` reads it as, `null` where it refuses the value. */
export interface GitHubRepositoryNameRow {
  readonly value: string;
  readonly repository: GitHubRepository | null;
}

/**
 * The rule as the source of a regular expression, unanchored, for a box's `pattern` attribute:
 * a browser compiles a `pattern` as `^(?:<pattern>)$` with the `v` flag, and checks the value
 * whole. Under that flag a bare hyphen inside a character class is a syntax error, and a browser
 * ignores a `pattern` it cannot compile, so each hyphen in a class is written `\-`.
 *
 * The owner is its class with its bound. The name is held by two lookaheads and then its class:
 * the first refuses the nine names that are empty, `.` or `..` once one or two trailing `.git`
 * are trimmed (`.`, `..`, `.git`, `..git`, `...git`, `.git.git` and the rest), and the second
 * takes at most 100 characters before one optional trailing `.git`, which is the bound on the
 * name the server stores. Each `.git` is matched in any letter case, as the server lower-cases a
 * name before it trims one.
 */
export const GITHUB_REPOSITORY_NAME_PATTERN =
  "[A-Za-z0-9][A-Za-z0-9_\\-]{0,38}/(?!\\.{0,2}(?:\\.[Gg][Ii][Tt]){0,2}$)(?=[A-Za-z0-9._\\-]{1,100}(?:\\.[Gg][Ii][Tt])?$)[A-Za-z0-9._\\-]+";

/** The pattern as a browser applies a `pattern` attribute: anchored, with the `v` flag. Every
 *  browser Dispatch's web app runs in has the flag, since the app already needs
 *  `Promise.withResolvers`, which came to each browser after it. */
const WHOLE_NAME = new RegExp(`^(?:${GITHUB_REPOSITORY_NAME_PATTERN})$`, "v");

/** `value` as it is, untrimmed, read by the rule: its halves as `refs.ParseGitHubRepo` answers
 *  them, or `undefined` where the rule refuses the value, which it does for every value the server
 *  refuses and for the two kinds the server reads more loosely (named above). */
export function parseGitHubRepository(value: string): GitHubRepository | undefined {
  if (!WHOLE_NAME.test(value)) {
    return undefined;
  }
  // The pattern takes exactly one `/`, between the owner and the name.
  const slash = value.indexOf("/");
  const name = value.slice(slash + 1).toLowerCase();
  return {
    owner: value.slice(0, slash).toLowerCase(),
    name: name.endsWith(".git") ? name.slice(0, -".git".length) : name,
  };
}

/**
 * Values with what the server reads each as, so that each part of the rule has a row a wrong
 * rule fails: the owner's first character, its characters and its bound; the name's characters,
 * its bound with and without `.git`, the suffix in either letter case, and each name refused for
 * being empty, `.` or `..` before or after a `.git` is trimmed; and the shape of the whole value.
 * No row is a value the server reads more loosely than the rule (the module's comment names
 * those), since the browser's pattern and the server would answer it apart.
 */
export const GITHUB_REPOSITORY_NAMES: readonly GitHubRepositoryNameRow[] = [
  { value: "owner/name", repository: { owner: "owner", name: "name" } },
  { value: "Owner/Repo.git", repository: { owner: "owner", name: "repo" } },
  { value: "owner/Repo.GIT", repository: { owner: "owner", name: "repo" } },
  { value: "owner/.github", repository: { owner: "owner", name: ".github" } },
  // The owner: a letter or digit first, then letters, digits, hyphens and underscores, 39 in all
  // at most. GitHub serves a doubled hyphen, a trailing one and a managed user's `_<shortcode>`.
  { value: `${"a".repeat(39)}/x`, repository: { owner: "a".repeat(39), name: "x" } },
  { value: `${"a".repeat(40)}/x`, repository: null },
  { value: "hello--world/x", repository: { owner: "hello--world", name: "x" } },
  { value: "ArtOfCode-/x", repository: { owner: "artofcode-", name: "x" } },
  { value: "mona-cat_octo/x", repository: { owner: "mona-cat_octo", name: "x" } },
  { value: "-owner/name", repository: null },
  { value: "_owner/x", repository: null },
  { value: "ow.ner/x", repository: null },
  // The name's bound is on the name stored, after one `.git` is trimmed.
  { value: `owner/${"a".repeat(100)}`, repository: { owner: "owner", name: "a".repeat(100) } },
  { value: `owner/${"a".repeat(101)}`, repository: null },
  { value: `owner/${"a".repeat(100)}.git`, repository: { owner: "owner", name: "a".repeat(100) } },
  { value: `owner/${"a".repeat(101)}.git`, repository: null },
  // The names that are empty, `.` or `..` as they are, once the stored form's `.git` is trimmed,
  // or once one more is.
  { value: "owner/.", repository: null },
  { value: "owner/..", repository: null },
  { value: "owner/.git", repository: null },
  { value: "owner/.GIT", repository: null },
  { value: "owner/..git", repository: null },
  { value: "owner/...git", repository: null },
  { value: "owner/.git.git", repository: null },
  { value: "owner/..git.git", repository: null },
  { value: "owner/...git.git", repository: null },
  // Names beside them that are none of those, which the rule takes: `x.git.git`, stored as
  // `x.git`, three dots, and a hyphen.
  { value: "owner/x.git.git", repository: { owner: "owner", name: "x.git" } },
  { value: "owner/...", repository: { owner: "owner", name: "..." } },
  { value: "owner/-", repository: { owner: "owner", name: "-" } },
  // The shape of the whole value.
  { value: "a/b/c", repository: null },
  { value: "owner", repository: null },
  { value: "/name", repository: null },
  { value: "owner/", repository: null },
  { value: "", repository: null },
  { value: "owner/na me", repository: null },
  { value: " owner/name", repository: null },
  { value: "owner/name#1", repository: null },
  // The name's characters: a character other than an ASCII letter, a digit, `.`, `-` or `_`.
  { value: "owner/né", repository: null },
];
