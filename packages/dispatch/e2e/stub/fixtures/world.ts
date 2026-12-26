export interface Person {
  readonly login: string;
}

export interface Project {
  readonly key: string;
  readonly name: string;
}

export interface Issue {
  readonly key: string;
  readonly title: string;
  readonly pinned: boolean;
}

export interface World {
  readonly signedInAs: Person;
  readonly projects: readonly Project[];
  readonly issues: readonly Issue[];
  readonly asksWaiting: number;
  readonly inbox: readonly unknown[];
  readonly credentialRequests: readonly unknown[];
  readonly at: string;
}

export interface WorldInput {
  readonly signedInAs?: Person;
  readonly projects?: readonly Project[];
  readonly issues?: readonly Issue[];
  readonly asksWaiting?: number;
  readonly inbox?: readonly unknown[];
  readonly credentialRequests?: readonly unknown[];
  readonly at?: string;
}

export function person(login = "alice"): Person {
  return { login };
}

export function project(given: Partial<Project> & { key: string }): Project {
  return { name: given.key, ...given };
}

export function issue(given: Partial<Issue> & { key: string }): Issue {
  return { pinned: false, title: given.key, ...given };
}

export function world(given: WorldInput = {}): World {
  return {
    asksWaiting: 0,
    at: "2026-01-01T00:00:00.000000Z",
    credentialRequests: [],
    inbox: [],
    issues: [],
    projects: [],
    signedInAs: person(),
    ...given,
  };
}
