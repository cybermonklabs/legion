export const OK = 0;

export const REFUSED = 1;

export const USAGE = 2;

/**
 * The status of a command whose `--deadline-at` had passed, or was less than 1 ms away, before it
 * sent anything: it sent nothing. `dispatch envoy-credential` exits 3, so this one is 4.
 */
export const DEADLINE_PASSED = 4;
