import { testNamedCases } from "../referenced-by-model-explore-fixture";
import { OWNER } from "../referenced-by-model-owner-fixture";

testNamedCases(OWNER, "refresh while open, fails after a close");
