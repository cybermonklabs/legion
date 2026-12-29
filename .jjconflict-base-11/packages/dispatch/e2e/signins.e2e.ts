/** @stack real the broker's machine list and a Revoke decided there */
import type { FakeSignIn } from "./fake-broker";
import { setSignIns } from "./fake-broker-helpers";
import { expect, test } from "./test";
import { withAlice } from "./users";

const aliceLaptop: FakeSignIn = {
  approve: true,
  created_at: "2026-10-28T09:00:00Z",
  last_used_at: "2026-11-01T18:30:00Z",
  machine: "workstations@example-project.iam.gserviceaccount.com",
  person: "alice",
  signin_id: "11111111-1111-4111-8111-111111111111",
  thumbprint: "aaaabbbbccccddddeeeeffffgggghhhhiiiijjjjkkk",
};
const aliceBuildBox: FakeSignIn = {
  approve: false,
  created_at: "2026-10-30T11:15:00Z",
  last_used_at: "2026-11-02T07:45:00Z",
  machine: "builders@example-project.iam.gserviceaccount.com",
  person: "alice",
  signin_id: "22222222-2222-4222-8222-222222222222",
  thumbprint: "lllmmmmnnnnooooppppqqqqrrrrssssttttuuuuvvv",
};
const bobLaptop: FakeSignIn = {
  approve: false,
  created_at: "2026-10-29T10:00:00Z",
  last_used_at: "2026-11-01T10:00:00Z",
  machine: "reviewers@example-project.iam.gserviceaccount.com",
  person: "bob",
  signin_id: "33333333-3333-4333-8333-333333333333",
  thumbprint: "wwwwxxxxyyyyzzzz0000111122223333444455556",
};

test("the sign-ins section marks the sign-in holding approve, and Revoke ends one on the broker", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await setSignIns([aliceLaptop, aliceBuildBox, bobLaptop]);

    await page.goto("/settings");
    const signIns = page.getByRole("region", { name: "Sign-ins" });
    await expect(signIns.getByRole("row")).toHaveCount(3);
    const laptopRow = signIns.getByRole("row").filter({ hasText: aliceLaptop.machine });
    const buildBoxRow = signIns.getByRole("row").filter({ hasText: aliceBuildBox.machine });
    await expect(laptopRow).toHaveCount(1);
    await expect(buildBoxRow).toHaveCount(1);
    await expect(signIns.getByRole("row").filter({ hasText: bobLaptop.machine })).toHaveCount(0);
    await expect(laptopRow.getByText(`key ${aliceLaptop.thumbprint.slice(0, 12)}…`)).toBeVisible();
    await expect(laptopRow.getByRole("cell", { name: "approve", exact: true })).toBeVisible();
    await expect(buildBoxRow.getByRole("cell", { name: "approve", exact: true })).toHaveCount(0);

    page.once("dialog", (dialog) => void dialog.accept());
    await laptopRow.getByRole("button", { name: "Revoke" }).click();
    await expect(laptopRow).toHaveCount(0);
    await expect(buildBoxRow).toHaveCount(1);

    await page.reload();
    const reloaded = page.getByRole("region", { name: "Sign-ins" });
    await expect(reloaded.getByRole("row")).toHaveCount(2);
    await expect(reloaded.getByRole("row").filter({ hasText: aliceBuildBox.machine })).toHaveCount(
      1
    );
    await expect(reloaded.getByRole("row").filter({ hasText: aliceLaptop.machine })).toHaveCount(0);
  });
});
