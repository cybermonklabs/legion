//go:build testhooks

package apitest

const KeyedBookkeepingSeed = `
	insert into request_keys (login, idempotency_key, request_digest, method, path)
	values ('alice', $1, 'digest', 'POST', '/test/a/writes')
`
