import { expect, test } from "bun:test";
import {
  type IssuePullRequestAttributionEventPayload,
  IssuePullRequestAttributionEventPayloadSchema,
  WrittenIssuePullRequestAttributionEventPayloadSchema,
} from "./dispatch-api";

const retained: IssuePullRequestAttributionEventPayload = {
  repo: "acme/widgets",
  number: 42,
  url: "https://github.com/acme/widgets/pull/42",
  from: "CORE-1",
  to: "CORE-2",
  source: "title_body",
};
const reason = 'the body\'s trailer "Dispatch: CORE-2"';

// If this test fails because it is brittle, delete it.
test("attribution move schemas require a written reason and retain optional read reasons", () => {
  const written = { ...retained, reason };
  expect(WrittenIssuePullRequestAttributionEventPayloadSchema.parse(written)).toEqual(written);
  for (const field of Object.keys(written)) {
    const missing = Object.fromEntries(Object.entries(written).filter(([key]) => key !== field));
    expect(WrittenIssuePullRequestAttributionEventPayloadSchema.safeParse(missing).success).toBe(
      false
    );
  }
  for (const invalid of ["", null, 42]) {
    expect(
      WrittenIssuePullRequestAttributionEventPayloadSchema.safeParse({
        ...retained,
        reason: invalid,
      }).success
    ).toBe(false);
  }
  expect(
    WrittenIssuePullRequestAttributionEventPayloadSchema.safeParse({ ...written, extra: true })
      .success
  ).toBe(false);

  expect(IssuePullRequestAttributionEventPayloadSchema.parse(retained)).toEqual(retained);
  const read: IssuePullRequestAttributionEventPayload =
    IssuePullRequestAttributionEventPayloadSchema.parse(written);
  expect(read.reason).toBe(reason);
  expect(read).toEqual(written);
  for (const endpoints of [{ from: null }, { to: null }]) {
    expect(
      IssuePullRequestAttributionEventPayloadSchema.parse({ ...written, ...endpoints })
    ).toEqual({ ...written, ...endpoints });
  }
});

test("attribution move schemas read the repository's id where Dispatch wrote one", () => {
  const written = { ...retained, reason, repository_id: 1296269 };
  expect(WrittenIssuePullRequestAttributionEventPayloadSchema.parse(written)).toEqual(written);
  expect(IssuePullRequestAttributionEventPayloadSchema.parse(written)).toEqual(written);
  expect(
    WrittenIssuePullRequestAttributionEventPayloadSchema.parse({ ...retained, reason })
  ).not.toHaveProperty("repository_id");
  for (const invalid of [0, -1, 1.5, "1296269", null]) {
    expect(
      WrittenIssuePullRequestAttributionEventPayloadSchema.safeParse({
        ...written,
        repository_id: invalid,
      }).success
    ).toBe(false);
  }
});
