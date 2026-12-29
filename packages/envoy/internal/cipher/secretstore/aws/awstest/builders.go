package awstest

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

func Secret(name, owner, tier, value string) LocalSecret {
	return fromMemory(policytest.Secret(name, owner, tier, value))
}

func TypeSecret(name, owner, tier, secretType, value string) LocalSecret {
	return fromMemory(policytest.TypeSecret(name, owner, tier, secretType, value))
}

func ListedSecret(name, owner, tier, requesters, value string) LocalSecret {
	return fromMemory(policytest.ListedSecret(name, owner, tier, requesters, value))
}

func Judged(s LocalSecret, seconds int, guidance string) LocalSecret {
	s.Tags = policytest.Judged(memory.Secret{Tags: s.Tags}, seconds, guidance).Tags
	return s
}

func Proxied(s LocalSecret, kind string) LocalSecret {
	s.Tags = policytest.Proxied(memory.Secret{Tags: s.Tags}, kind).Tags
	return s
}

func Narrowed(s LocalSecret) LocalSecret {
	s.Tags = policytest.Narrowed(memory.Secret{Tags: s.Tags}).Tags
	return s
}

func fromMemory(s memory.Secret) LocalSecret {
	return LocalSecret{Name: s.Name, KmsKeyID: KeyARN, Tags: s.Tags, Value: s.Value}
}
