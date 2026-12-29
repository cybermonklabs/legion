-- replaces: 20261130181734_artifact_reviews_carries_version_backfill.up.sql sha256:42d41be61791fe380e2882c85c9d3fc3b8116fed51ccbdc036e42684081f97a9
-- replaces: 20261130181734_artifact_reviews_carries_version_backfill.up.sql sha256:e9a85f88006a83e17491cdb80682516466baef76a5f4e905336079134f031ebe
-- replaces: 20261130181734_artifact_reviews_carries_version_backfill.up.sql sha256:c7d9d292f7b45b3379d21bd983b2c38a200e60ef7298b2112981e4d40abe11f8
update artifact_reviews
set carries_version = artifact_review_carried_version(artifact_id, version, state, actor, reason)
where state = 'approved'
  and reason like 'Carried forward from the approval of version %'
  and carries_version is distinct from artifact_review_carried_version(artifact_id, version, state, actor, reason);
