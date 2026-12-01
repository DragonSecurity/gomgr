package cmd

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/DragonSecurity/gomgr/internal/config"
	insync "github.com/DragonSecurity/gomgr/internal/sync"
	"github.com/DragonSecurity/gomgr/internal/util"
)

var syncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Synchronize org state to match YAML configuration",
	Example: `  gomgr sync -c ./config
  gomgr sync -c ./config --dry
  gomgr sync -c ./config --timeout 5m --audit-log
  gomgr sync -c ./config --continue-on-error`,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if cfgDir == "" {
			return fmt.Errorf("--config/-c flag is required")
		}

		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		if debug {
			util.EnableDebug()
		}
		util.AuditLog = auditLog

		cfg, err := config.Load(cfgDir)
		if err != nil {
			return err
		}

		client, err := newClient(ctx, cfg)
		if err != nil {
			return err
		}

		plan, err := insync.BuildPlan(ctx, client, cfg)
		if err != nil {
			return err
		}

		return reportAndApply(cmd, plan, dryRun, detailedExitCode, func() error {
			return insync.ApplyWithOptions(ctx, client, plan, insync.ApplyOptions{ContinueOnError: continueOnError})
		})
	},
}

// reportAndApply prints the plan and its summary, then either stops (dry run)
// or calls apply. The summary is printed on both paths because it is the only
// place warnings appear: a run without --dry used to print the plan and go
// straight to applying it, so every warning the plan carried was dropped. That
// is the run with nobody reviewing a dry run first (a break-glass apply), which
// is the run that needs them most.
func reportAndApply(cmd *cobra.Command, plan util.Plan, dry, detailedExitCode bool, apply func() error) error {
	if err := util.PrintPlan(plan); err != nil {
		return fmt.Errorf("print plan: %w", err)
	}
	util.PrintSummary(plan)

	if dry {
		util.Infof("dry-run: no changes applied")
		if detailedExitCode && plan.HasChanges() {
			// Silenced by Execute; the plan above is the output that matters.
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			return ErrPendingChanges
		}
		return nil
	}
	return apply()
}

func init() {
	rootCmd.AddCommand(syncCmd)
}
