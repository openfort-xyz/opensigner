package main

import (
	"cmp"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var db *gorm.DB

// ponytail: fixed pool size, read it from the environment if a deployment
// needs a different one.
const (
	dbMaxConns        = 20
	dbConnMaxIdleTime = 5 * time.Minute
)

func postgresDSN(host, port, name, user, password, sslmode string) string {
	dsn := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, password),
		Host:     net.JoinHostPort(host, port),
		Path:     "/" + name,
		RawQuery: url.Values{"sslmode": {sslmode}}.Encode(),
	}
	return dsn.String()
}

func initDB() error {
	host := os.Getenv("DB_HOST")
	port := os.Getenv("DB_PORT")
	name := os.Getenv("DB_NAME")
	user := os.Getenv("DB_USER")
	if host == "" || port == "" || name == "" || user == "" {
		return fmt.Errorf("DB_HOST, DB_PORT, DB_NAME, and DB_USER environment variables must be set")
	}

	dsn := postgresDSN(host, port, name, user, os.Getenv("DB_PASS"), cmp.Or(os.Getenv("DB_SSLMODE"), "require"))
	newDB, err := gorm.Open(postgres.New(postgres.Config{
		DSN:                  dsn,
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		// The default logger prints every statement that fails or runs slowly
		// with its values inlined, which puts user ids, addresses and share
		// ciphertexts in the log, and reports each ordinary "no such row" as
		// an error.
		Logger: logger.New(log.New(os.Stderr, "", log.LstdFlags), logger.Config{
			SlowThreshold:             200 * time.Millisecond,
			LogLevel:                  logger.Warn,
			IgnoreRecordNotFoundError: true,
			ParameterizedQueries:      true,
		}),
	})
	if err != nil {
		return err
	}

	pool, err := newDB.DB()
	if err != nil {
		return err
	}
	pool.SetMaxOpenConns(dbMaxConns)
	pool.SetMaxIdleConns(dbMaxConns)
	pool.SetConnMaxIdleTime(dbConnMaxIdleTime)

	if err := newDB.AutoMigrate(&Device{}, &Signer{}, &Account{}, &MigratedAccountData{}); err != nil {
		return err
	}

	db = newDB
	return nil
}

// assertSharesAreBound fails when any stored share predates the device-bound
// ciphertext format. This release reads only bound shares, so booting against a
// legacy store would break wallet recovery for every affected user.
func assertSharesAreBound() error {
	var unbound int64
	err := db.Model(&Device{}).
		Where("share NOT LIKE ?", boundSharePrefix+"%").
		Count(&unbound).Error
	if err != nil {
		return fmt.Errorf("failed to check stored share format: %w", err)
	}
	if unbound > 0 {
		return fmt.Errorf(
			"%d stored share(s) are not in the bound %q format; this release cannot read them. "+
				"Re-register the affected devices on a fresh share store before deploying",
			unbound, boundSharePrefix,
		)
	}
	return nil
}
