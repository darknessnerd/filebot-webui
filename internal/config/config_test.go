package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/darknessnerd/filebot-webui/internal/domain"
)

func TestParseMediaRoots(t *testing.T) {
	t.Run("list with labels, bare path, duplicate and blanks", func(t *testing.T) {
		got, err := ParseMediaRoots(" movies=/media/movies , /mnt/tv ,, anime=/mnt/tv/ ", "/ignored")
		require.NoError(t, err)
		assert.Equal(t, []domain.MediaRoot{
			{Label: "movies", Path: "/media/movies"},
			{Label: "tv", Path: "/mnt/tv"},
		}, got)
	})

	t.Run("falls back to legacy MEDIA_ROOT", func(t *testing.T) {
		got, err := ParseMediaRoots("", "/media")
		require.NoError(t, err)
		assert.Equal(t, []domain.MediaRoot{{Label: "media", Path: "/media"}}, got)
	})

	t.Run("nothing set", func(t *testing.T) {
		got, err := ParseMediaRoots("", "")
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("entry without path is an error", func(t *testing.T) {
		_, err := ParseMediaRoots("movies=", "")
		assert.Error(t, err)
	})
}
