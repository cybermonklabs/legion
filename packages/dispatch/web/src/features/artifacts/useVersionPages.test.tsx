import { expect, spyOn, test } from "bun:test";
import type { Version } from "@legion/contracts";
import { screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import { MoreVersions, useVersionPages } from "./useVersionPages";

const NONE: readonly Version[] = [];

function Versions(): ReactNode {
  return <MoreVersions older={useVersionPages("spec", 2, NONE, true).older} />;
}

test("older versions that Dispatch refuses are named, with no Retry", async () => {
  const read = spyOn(api, "listArtifactVersions").mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "no" })
  );
  const view = renderWithQueries(<Versions />);
  try {
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load older versions.");
    expect(screen.queryByText("Retry loading versions")).toBeNull();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});
