import { expect } from "bun:test";
import type { NativeGapReport } from "../../src/native/host";
import type { CatchupService } from "./catchup-service";
import type { NativeSessionUser } from "./cluster";
import type { HostStandIn } from "./host-stand-in";

/**
 * The catch-up service can answer a first registration's acknowledged attempt with a second
 * challenge, over the creation record it wrote, when a write to any key of envoy_context_records
 * refused its commit. A row whose pass condition says that no gap is reported, or that only
 * retention gaps are, leaves out the reports such a challenge brings, each of which must be the
 * `context_unknown` of its context asked before its first registration committed.
 */
export interface FirstRegistrationReports {
  /** `stand` as the session's host, each gap report it is asked for kept beside whether a
   *  registration of `user` had committed since this host was made. */
  readonly host: HostStandIn;
  /**
   * The reports asked for so far, which a row leaves out: each must be the `context_unknown` of
   * `user`'s context, asked for before the session's first registration committed. Their count.
   */
  leftOut(): number;
}

export function firstRegistrationReports(
  service: CatchupService,
  user: NativeSessionUser,
  stand: HostStandIn
): FirstRegistrationReports {
  const asked: { readonly report: NativeGapReport; readonly afterCommit: boolean }[] = [];
  const commits = () =>
    service.requestsOf("register", user).filter((request) => isCommit(request.answer)).length;
  const before = commits();
  return {
    host: {
      ...stand,
      reportGap: (gap) => {
        asked.push({ report: gap, afterCommit: commits() > before });
        return stand.reportGap(gap);
      },
    },
    leftOut: () => {
      expect(
        asked.map(({ report, afterCommit }) => ({
          mailbox: report.mailbox,
          kind: report.kind,
          ctx: "ctx" in report ? report.ctx : undefined,
          afterCommit,
        }))
      ).toEqual(
        asked.map(() => ({
          mailbox: "context",
          kind: "context_unknown",
          ctx: user.ctx,
          afterCommit: false,
        }))
      );
      return asked.length;
    },
  };
}

/** Whether `answer`, the body of a registration's answer, is a commit; an error's is empty. */
function isCommit(answer: string | undefined): boolean {
  if (answer === undefined || answer === "") return false;
  const body: unknown = JSON.parse(answer);
  return typeof body === "object" && body !== null && "commit" in body;
}
