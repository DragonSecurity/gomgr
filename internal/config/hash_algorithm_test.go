package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_HashAlgorithm(t *testing.T) {
	tests := []struct {
		name      string
		appExtra  string
		reposYAML string
		teamRepos string
		wantErr   string
	}{
		{name: "default sha256", appExtra: "default_hash_algorithm: sha256\n", teamRepos: "  api: push\n"},
		{name: "default sha1", appExtra: "default_hash_algorithm: sha1\n", teamRepos: "  api: push\n"},
		{name: "default invalid", appExtra: "default_hash_algorithm: SHA-256\n", teamRepos: "  api: push\n",
			wantErr: "default_hash_algorithm"},
		{name: "repos.yaml override", reposYAML: "repos:\n  api:\n    hash_algorithm: sha1\n", teamRepos: "  api: push\n"},
		{name: "team entry override", teamRepos: "  api:\n    permission: push\n    hash_algorithm: sha256\n"},
		{name: "repos.yaml invalid", reposYAML: "repos:\n  api:\n    hash_algorithm: md5\n", teamRepos: "  api: push\n",
			wantErr: `invalid hash_algorithm "md5"`},
		{name: "team entry empty", teamRepos: "  api:\n    permission: push\n    hash_algorithm: \"\"\n",
			wantErr: "invalid hash_algorithm"},
		{name: "not a string", reposYAML: "repos:\n  api:\n    hash_algorithm: 256\n", teamRepos: "  api: push\n",
			wantErr: "must be a string"},
		{name: "refused with from", reposYAML: "repos:\n  api:\n    from: tmpl\n    hash_algorithm: sha256\n",
			teamRepos: "  api: push\n", wantErr: "cannot be combined with from"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeSplitConfig(t, tt.reposYAML, tt.teamRepos)
			if tt.appExtra != "" {
				writeFile(t, filepath.Join(dir, "app.yaml"), "org: myorg\n"+tt.appExtra)
			}
			_, err := Load(dir)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}
