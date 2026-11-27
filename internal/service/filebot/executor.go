package filebot

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/darknessnerd/filebot-webui/internal/domain"
	"github.com/darknessnerd/filebot-webui/internal/logger"
)

const shellMetachars = "$`;&|><\n\r"

type Engine interface {
	Execute(ctx context.Context, job domain.FileBotJob) (domain.FileBotResult, error)
}

type Service struct {
	mediaRoots      []string
	engine          Engine
	log             logger.Logger
	allowedDB       map[string]bool
	allowedAction   map[domain.Action]bool
	allowedConflict map[string]bool
}

// New builds a Service that accepts a single output root.
func New(mediaRoot string, engine Engine, log logger.Logger) *Service {
	return NewMulti([]string{mediaRoot}, engine, log)
}

// NewMulti builds a Service that accepts output under any of the given roots.
func NewMulti(mediaRoots []string, engine Engine, log logger.Logger) *Service {
	cleaned := make([]string, 0, len(mediaRoots))
	for _, r := range mediaRoots {
		cleaned = append(cleaned, filepath.Clean(r))
	}
	return &Service{
		mediaRoots: cleaned,
		engine:     engine,
		log:        log,
		allowedDB:  map[string]bool{"TheMovieDB": true, "TheMovieDB::TV": true, "AniDB": true},
		allowedAction: map[domain.Action]bool{
			domain.ActionMove:     true,
			domain.ActionCopy:     true,
			domain.ActionSymlink:  true,
			domain.ActionHardlink: true,
			domain.ActionTest:     true,
		},
		allowedConflict: map[string]bool{"skip": true, "replace": true, "auto": true, "index": true, "fail": true},
	}
}

func (s *Service) Execute(ctx context.Context, job domain.FileBotJob) (domain.FileBotResult, error) {
	if err := s.validate(job); err != nil {
		return domain.FileBotResult{}, err
	}

	s.log.Info().
		Str("action", string(job.Action)).
		Str("db", job.DB).
		Int("source_count", len(job.SourcePaths)).
		Msg("filebot: starting job")

	result, err := s.engine.Execute(ctx, job)
	if err != nil {
		s.log.Warn().Err(err).Str("action", string(job.Action)).Msg("filebot: job failed")
		return result, err
	}

	s.log.Info().
		Str("action", string(job.Action)).
		Int("source_count", len(job.SourcePaths)).
		Msg("filebot: job complete")
	return result, nil
}

func (s *Service) validate(job domain.FileBotJob) error {
	if !s.allowedDB[job.DB] {
		return fmt.Errorf("%w: --db %q not allowed", domain.ErrInvalidArg, job.DB)
	}
	if !s.allowedAction[job.Action] {
		return fmt.Errorf("%w: --action %q not allowed", domain.ErrInvalidArg, job.Action)
	}
	if !s.allowedConflict[job.Conflict] {
		return fmt.Errorf("%w: --conflict %q not allowed", domain.ErrInvalidArg, job.Conflict)
	}

	if !s.underMediaRoot(job.Output) {
		return fmt.Errorf("%w: --output %q is outside the configured media roots", domain.ErrInvalidArg, job.Output)
	}

	for i, p := range job.SourcePaths {
		if strings.ContainsAny(p, shellMetachars) {
			return fmt.Errorf("%w: source_paths[%d] contains shell metacharacters", domain.ErrInvalidArg, i)
		}
	}

	if err := rejectMetachars("--filter", job.Filter); err != nil {
		return err
	}
	if err := rejectMetachars("--q", job.Query); err != nil {
		return err
	}
	return nil
}

// underMediaRoot reports whether output equals or sits below one of the roots.
// Separator guard prevents /media2 matching a /media root.
func (s *Service) underMediaRoot(output string) bool {
	clean := filepath.Clean(output)
	for _, root := range s.mediaRoots {
		if clean == root || strings.HasPrefix(clean, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func rejectMetachars(argName, value string) error {
	if strings.ContainsAny(value, shellMetachars) {
		return fmt.Errorf("%w: %s contains shell metacharacters", domain.ErrInvalidArg, argName)
	}
	return nil
}
