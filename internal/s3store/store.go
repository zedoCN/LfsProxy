package s3store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/zedoCN/LfsProxy/internal/config"
)

type Store struct {
	client *s3.Client
	signer *s3.PresignClient
	config config.S3
}

func New(c config.S3, expiry int) (*Store, error) {
	region := c.Region
	if region == "" {
		region = "us-east-1"
	}
	options := s3.Options{
		Region: region, Credentials: credentials.NewStaticCredentialsProvider(c.AccessKey, c.SecretKey, ""),
		UsePathStyle: c.ForcePathStyle, EndpointOptions: s3.EndpointResolverOptions{DisableHTTPS: !c.UseSSL},
		// Git LFS supplies the PUT body after this service signs the URL.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		HTTPClient:                 &http.Client{Timeout: 20 * time.Second},
	}
	if c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, errors.New("invalid Lfs.S3.Endpoint URL")
		}
		options.BaseEndpoint = aws.String(c.Endpoint)
	}
	client := s3.New(options)
	return &Store{client, s3.NewPresignClient(client, func(o *s3.PresignOptions) { o.Expires = time.Duration(expiry) * time.Second }), c}, nil
}

func (s *Store) Check(ctx context.Context) error {
	_, err := s.client.GetBucketLocation(ctx, &s3.GetBucketLocationInput{Bucket: aws.String(s.config.BucketName)})
	return err
}

func (s *Store) Key(repository, oid string) string {
	key := oid[:2] + "/" + oid[2:4] + "/" + oid
	if s.config.PerRepoStorage {
		key = repository + "/" + key
	}
	if prefix := s.config.RootPathPrefix; prefix != "" {
		key = strings.TrimSuffix(prefix, "/") + "/" + key
	}
	return key
}

func (s *Store) Size(ctx context.Context, key string) (int64, bool, error) {
	head, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.config.BucketName, Key: &key})
	if err != nil {
		var resp *smithyhttp.ResponseError
		if errors.As(err, &resp) && resp.HTTPStatusCode() == 404 {
			return 0, false, nil
		}
		return 0, false, err
	}
	if head.ContentLength == nil {
		return 0, false, fmt.Errorf("no content length in object metadata")
	}
	return *head.ContentLength, true, nil
}

func (s *Store) Presign(ctx context.Context, key string, upload bool) (string, error) {
	if upload {
		result, err := s.signer.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: &s.config.BucketName, Key: &key})
		if err != nil {
			return "", err
		}
		return result.URL, nil
	}
	result, err := s.signer.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.config.BucketName, Key: &key})
	if err != nil {
		return "", err
	}
	return result.URL, nil
}
