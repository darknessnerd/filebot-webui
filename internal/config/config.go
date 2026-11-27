package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/darknessnerd/filebot-webui/internal/domain"
	"github.com/joho/godotenv"
)

type Config struct {
	ServerHost string
	ServerPort string

	JWTSecret    string
	JWTExpiresIn time.Duration
	JWTIssuer    string

	PlexClientID              string
	PlexRedirectURL           string
	TMDBAccessToken           string
	AniDBClient               string
	AniDBClientVer            string
	AniDBProtoVer             string
	AniDBBaseURL              string
	AniDBTitlesFile           string
	AniDBTitlesURL            string
	AniDBRefreshTitlesOnStart bool
	AniDBSchedulerEnabled     bool
	AniDBSchedulerInterval    time.Duration
	AniDBMinFetchInterval     time.Duration

	DelugeHost     string
	DelugePort     string
	DelugeUsername string
	DelugePassword string

	MediaRoot  string             // default (first) output root
	MediaRoots []domain.MediaRoot // all allowed output roots
	DiskPaths  string             // optional "label=path,..." extra mounts for the disk widget

	DBType     string
	DBDatabase string
	DBHost     string
	DBPort     string
	DBUsername string
	DBPassword string
	DBSSLMode  string

	LogLevel string
	Debug    bool
	DevMode  bool
}

func Load() (*Config, error) {
	_ = godotenv.Load()

	cfg := &Config{
		ServerHost:      getEnv("SERVER_HOST", "0.0.0.0"),
		ServerPort:      getEnv("SERVER_PORT", "8080"),
		JWTIssuer:       getEnv("JWT_ISSUER", "filebot-webui"),
		PlexClientID:    getEnv("PLEX_CLIENT_ID", ""),
		PlexRedirectURL: getEnv("PLEX_REDIRECT_URL", ""),
		TMDBAccessToken: getEnv("TMDB_ACCESS_TOKEN", ""),
		AniDBClient:     getEnv("ANIDB_CLIENT", ""),
		AniDBClientVer:  getEnv("ANIDB_CLIENTVER", ""),
		AniDBProtoVer:   getEnv("ANIDB_PROTOVER", "1"),
		AniDBBaseURL:    getEnv("ANIDB_BASE_URL", "http://api.anidb.net:9001/httpapi"),
		AniDBTitlesFile: getEnv("ANIDB_TITLES_FILE", ""),
		AniDBTitlesURL:  getEnv("ANIDB_TITLES_URL", ""),
		DelugeHost:      getEnv("DELUGE_HOST", ""),
		DelugePort:      getEnv("DELUGE_PORT", "8112"),
		DelugeUsername:  getEnv("DELUGE_USERNAME", ""),
		DelugePassword:  getEnv("DELUGE_PASSWORD", ""),
		DBType:          getEnv("DB_TYPE", "sqlite"),
		DBDatabase:      getEnv("DB_DATABASE", "./data/app.db"),
		DBHost:          getEnv("DB_HOST", "localhost"),
		DBPort:          getEnv("DB_PORT", "5432"),
		DBUsername:      getEnv("DB_USERNAME", ""),
		DBPassword:      getEnv("DB_PASSWORD", ""),
		DBSSLMode:       getEnv("DB_SSL_MODE", "disable"),
		LogLevel:        getEnv("LOG_LEVEL", "info"),
		DiskPaths:       getEnv("DISK_PATHS", ""),
	}

	cfg.Debug, _ = strconv.ParseBool(getEnv("DEBUG", "false"))
	cfg.DevMode, _ = strconv.ParseBool(getEnv("DEV_MODE", "false"))
	cfg.AniDBRefreshTitlesOnStart, _ = strconv.ParseBool(getEnv("ANIDB_REFRESH_TITLES_ON_START", "false"))
	cfg.AniDBSchedulerEnabled, _ = strconv.ParseBool(getEnv("ANIDB_SCHEDULER_ENABLED", "false"))

	siStr := getEnv("ANIDB_SCHEDULER_INTERVAL", "12h")
	schedulerInterval, err := time.ParseDuration(siStr)
	if err != nil {
		return nil, fmt.Errorf("invalid ANIDB_SCHEDULER_INTERVAL %q: %w", siStr, err)
	}
	cfg.AniDBSchedulerInterval = schedulerInterval

	mfStr := getEnv("ANIDB_MIN_FETCH_INTERVAL", "24h")
	minFetchInterval, err := time.ParseDuration(mfStr)
	if err != nil {
		return nil, fmt.Errorf("invalid ANIDB_MIN_FETCH_INTERVAL %q: %w", mfStr, err)
	}
	cfg.AniDBMinFetchInterval = minFetchInterval

	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return nil, errors.New("JWT_SECRET is required")
	}
	cfg.JWTSecret = secret

	roots, err := ParseMediaRoots(os.Getenv("MEDIA_ROOTS"), os.Getenv("MEDIA_ROOT"))
	if err != nil {
		return nil, err
	}
	if len(roots) == 0 {
		if !cfg.DevMode {
			return nil, errors.New("MEDIA_ROOT or MEDIA_ROOTS is required")
		}
		roots = []domain.MediaRoot{{Label: "media", Path: "/dev/null/media"}}
	}
	if !cfg.DevMode {
		for _, r := range roots {
			if _, err := os.Stat(r.Path); err != nil {
				return nil, fmt.Errorf("media root %q does not exist: %w", r.Path, err)
			}
		}
	}
	cfg.MediaRoots = roots
	cfg.MediaRoot = roots[0].Path

	expStr := getEnv("JWT_EXPIRES_IN", "24h")
	exp, err := time.ParseDuration(expStr)
	if err != nil {
		return nil, fmt.Errorf("invalid JWT_EXPIRES_IN %q: %w", expStr, err)
	}
	cfg.JWTExpiresIn = exp

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// ParseMediaRoots builds the allowed output roots. rootsEnv is a comma-separated
// list of "label=path" (or bare "path") entries; when empty, singleRoot
// (the legacy MEDIA_ROOT) is used, labelled "media". Paths are made absolute and
// duplicates are dropped. Returns nil when neither is set.
func ParseMediaRoots(rootsEnv, singleRoot string) ([]domain.MediaRoot, error) {
	var entries []string
	if strings.TrimSpace(rootsEnv) != "" {
		entries = strings.Split(rootsEnv, ",")
	} else if strings.TrimSpace(singleRoot) != "" {
		entries = []string{"media=" + strings.TrimSpace(singleRoot)}
	}

	var roots []domain.MediaRoot
	seen := map[string]bool{}
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		label, path, found := strings.Cut(entry, "=")
		if !found {
			path = label
			label = ""
		}
		path = strings.TrimSpace(path)
		if path == "" {
			return nil, fmt.Errorf("MEDIA_ROOTS entry %q has no path", entry)
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("MEDIA_ROOTS %q: %w", path, err)
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		label = strings.TrimSpace(label)
		if label == "" {
			label = filepath.Base(abs)
		}
		roots = append(roots, domain.MediaRoot{Label: label, Path: abs})
	}
	return roots, nil
}
