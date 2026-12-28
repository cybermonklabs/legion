import { SETUPS, testEverySequence } from "../referenced-by-model-fixture";
import { OWNER } from "../referenced-by-model-owner-fixture";

testEverySequence(
  OWNER,
  SETUPS.filter((setup) => setup.form.surface === "details" && setup.group === "45c46=")
);
