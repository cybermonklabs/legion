package store

import (
	"context"
	"fmt"
)

// ConvertedProxyHosts is every host a conversion ever wrote into a profile's own proxy kind, the
// rows a later change removed included, each once and sorted. It is the one thing that tells a
// name of a mounted proxy certificate that a conversion approved from a name nobody approved:
// a person who removes the last profile of a host leaves the certificate naming it, and so does a
// pod whose certificate was issued before the removal. It answers nothing about what is served now.
func (s *Store) ConvertedProxyHosts(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `select distinct host
		from cedar_profiles p join policy_changes c on c.id = p.change_id
		cross join lateral jsonb_array_elements_text(case when jsonb_typeof(p.private_kind->'hosts') = 'array'
			then p.private_kind->'hosts' else '[]'::jsonb end) as h(host)
		where c.via = 'conversion'
		order by host`)
	if err != nil {
		return nil, fmt.Errorf("read the hosts the conversion wrote: %w", err)
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, fmt.Errorf("read the hosts the conversion wrote: %w", err)
		}
		hosts = append(hosts, host)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the hosts the conversion wrote: %w", err)
	}
	return hosts, nil
}
