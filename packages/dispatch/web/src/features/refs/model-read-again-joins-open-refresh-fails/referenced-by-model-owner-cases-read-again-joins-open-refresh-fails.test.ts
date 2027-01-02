import { testNamedCases } from "../referenced-by-model-explore-fixture";
import { OWNER } from "../referenced-by-model-owner-fixture";

testNamedCases(OWNER, "read again joins an open, refresh fails after the end");
