import size_ratchet_test as t

NEW = "//packages/envoy/testwait/slotwait:slotwait_test"


class PlantedNewSlowTarget(t.SizeRatchetTest):
    def test_the_prs_new_target_as_declared_passes(self):
        self.check([t.rule(deadline=180), t.rule(NEW, size="small")], t.row())

    def test_the_prs_new_target_made_slow_is_refused(self):
        self.check(
            [t.rule(deadline=180), t.rule(NEW, size="medium")],
            t.row(),
            errors=(f"{NEW}: unlisted test budget (medium, moderate, -)",),
        )

    def test_an_exception_row_for_it_is_refused(self):
        self.check(
            [t.rule(deadline=180), t.rule(NEW, size="medium")],
            t.row() + t.row(NEW, deadline=None),
            errors=("exception added after the change base",),
        )


del t.SizeRatchetTest
