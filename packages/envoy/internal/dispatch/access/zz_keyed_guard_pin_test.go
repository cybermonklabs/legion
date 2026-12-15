package access

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Scratch-only: VisibleProjectsSQL, a variable now, is held byte for byte to the text main's
// function of that name (b8d5819464c5) answered, copied below.

func oldVisibleProjectsSQL() string {
	return fragment("VisibleProjectsSQL", `
		with deployment as (
			select exists (select 1 from public.projects where visibility = 'private') as private
		), person as (
			select $1::text as person,
				case when $1::text is null then null
					else coalesce(
						(select member_kind from people where email = $1::text),
						case when $2::boolean then 'full' end)
				end as member_kind
		), viewer as (
			select person.person, person.member_kind,
				coalesce(person.member_kind = 'restricted', false) as restricted,
				coalesce(cardinality($4::text[]), 0) > 0 as listed,
				deployment.private
			from deployment, person
		)
		select
			coalesce(jsonb_agg(p.key order by p.key collate "C") filter (where
				(viewer.person is null or `+store.PersonSeesProjectSQL("viewer.person", "viewer.member_kind", "p")+`)
				and ((viewer.person is not null and not $3::boolean)
					or case when viewer.restricted and viewer.listed
						then p.key = any($4::text[])
						else p.visibility = 'public' or coalesce(p.key = any($4::text[]), false)
					end)), '[]'::jsonb),
			viewer.restricted,
			viewer.private,
			viewer.listed and (not $2::boolean or viewer.private or viewer.restricted)
		from viewer
		left join public.projects p on true
		group by viewer.person, viewer.member_kind, viewer.restricted, viewer.listed, viewer.private`)
}

func TestPinStatementsVisibleProjectsSQL(t *testing.T) {
	t.Parallel()
	old := oldVisibleProjectsSQL()
	if VisibleProjectsSQL != old {
		t.Errorf("VisibleProjectsSQL is\n%q\nwant main's\n%q", VisibleProjectsSQL, old)
	}
	if VisibleProjectsSQL == old+" " {
		t.Error("control: the comparison passes a text one byte off main's")
	}
}
