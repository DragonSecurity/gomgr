package config

import "fmt"

// The two Git object formats GitHub accepts when creating a repository.
const (
	HashSHA1   = "sha1"
	HashSHA256 = "sha256"
)

// ValidHashAlgorithm reports whether s is a hash algorithm gomgr can send, with
// the empty string meaning "not stated".
func ValidHashAlgorithm(s string) bool {
	return s == "" || s == HashSHA1 || s == HashSHA256
}

// ParseRepoHashAlgorithm reads hash_algorithm off one repository entry.
//
// It is refused alongside `from:`. A repository created from a template goes
// through GitHub's generate endpoint, which takes no algorithm, so the two
// together describe a repository gomgr has no way to create — and the key
// would otherwise sit there looking as if it had been honoured.
func ParseRepoHashAlgorithm(m map[string]any) (string, error) {
	raw, has := m["hash_algorithm"]
	if !has {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("hash_algorithm must be a string, got %T", raw)
	}
	if s == "" || !ValidHashAlgorithm(s) {
		return "", fmt.Errorf("invalid hash_algorithm %q (must be %s or %s)", s, HashSHA1, HashSHA256)
	}
	if from, _ := m["from"].(string); from != "" {
		return "", fmt.Errorf("hash_algorithm cannot be combined with from: %q — "+
			"GitHub creates a repository from a template without taking an algorithm", from)
	}
	return s, nil
}

func validateRepoHashAlgorithm(where string, val any) error {
	m, ok := asStringMap(val)
	if !ok {
		return nil
	}
	if _, err := ParseRepoHashAlgorithm(m); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	return nil
}
