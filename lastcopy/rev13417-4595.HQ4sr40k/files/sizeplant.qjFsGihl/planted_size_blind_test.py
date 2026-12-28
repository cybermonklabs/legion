import size_ratchet_test as t

NEW = "//bazel/go:case_cap_reexec_test"


class BlindControl(t.SizeRatchetTest):
    def test_expects_a_refusal_for_the_small_declaration(self):
        self.check(
            [t.rule(deadline=180), t.rule(NEW, size="small")],
            t.row(),
            errors=(f"{NEW}: unlisted test budget (medium, moderate, -)",),
        )


del t.SizeRatchetTest
