package sync

import (
	"fmt"

	"github.com/DragonSecurity/gomgr/internal/gh"
	"github.com/DragonSecurity/gomgr/internal/provider"
)

// Features no provider but GitHub has, as named in the error for using one.
const (
	featureRulesets          = "rulesets"
	featureCustomRoles       = "custom repository roles"
	featureImmutableReleases = "immutable releases"
)

// requireGitHub returns the GitHub client behind p, for the features that are
// GitHub's alone. Those are written against GitHub's own types on purpose:
// there is no second implementation for an abstraction to be shaped by.
//
// Callers ask only once a configuration needs the feature, so that one which
// does not works on any provider.
func requireGitHub(p provider.Provider, feature string) (*gh.Client, error) {
	c, ok := p.(*gh.Client)
	if !ok {
		return nil, fmt.Errorf("%s are only supported on GitHub", feature)
	}
	return c, nil
}
